package billing

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/routingpolicy"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/routing"
	"hanzo.ai/commerce/secrets"
	"hanzo.ai/commerce/thirdparty/egress"
)

// currentSeedLevel is what the seed knows how to make today: 1 the processors, the crypto
// deposit accounts, and managed custody/exchange accounts; 2 every processor's own account
// as well (Stripe, Square, PayPal and the rest). A policy seeded at a lower level was made
// by a build that did not know these accounts, and is topped up once (topUpSeed).
const currentSeedLevel = 2

// seedRuntime writes the platform policy's first version from the environment the
// deployment was configured with, once, and tops up a policy an older build seeded.
//
// A store that has never held the policy gets the whole seed. A policy seeded at a lower
// level is read once more: each account the environment supplies that the policy lacks is
// added, an account the policy already holds is never touched (an admin may have edited
// it), and the policy's processors and rails are left as they are. After either, the
// policy carries the current level and nothing reads the environment again.
//
// What it carries over: the processors COMMERCE_CHARGE_PROCESSORS named (Stripe alone
// where it was unset and a Stripe key was set, every processor where neither was), the
// crypto deposit accounts CRYPTO_DEPOSIT_* described, the MPC endpoint, any managed
// exchange/custody account whose credentials were set, and every processor's own account.
// Secrets are never copied: an account holds the KMS path they live at.
func seedRuntime(ctx context.Context) (routing.Policy, int, error) {
	row, found, err := getRoutingPolicy(ctx, routingpolicy.Platform)
	if err != nil {
		return routing.Policy{}, 0, err
	}
	if found && seeded(row.Rules) && seedLevel(row.Rules) >= currentSeedLevel {
		pol, migrated := policyOf(row)
		if len(pol.Accounts) > 0 {
			if migrated {
				rewritten := policyRow(pol, row.By, row.Version)
				rewritten.Rules = unmarkSeeded(rewritten.Rules)
				if perr := routingpolicy.Put(ctx, routingpolicy.Platform, rewritten); perr != nil {
					log.Warn("routing: the policy of %q was read in its old shape and not rewritten: %v", routingpolicy.Platform, perr)
				}
			}
			return applyEnvDisabledProcessors(pol), row.Version, nil
		}
	}
	pol := routing.Default()
	var version int
	by := "system:env-seed"
	note := "seeded once from the deployment's environment"
	if found {
		pol, _ = policyOf(row)
		version = row.Version
		by = row.By
		{
			// A stored policy (seeded by a build that knew fewer accounts, or written by an admin
			// with none): add the accounts it lacks, and change nothing the admin set.
			scratch := routing.Default()
			scratch.Accounts = nil
			seedFromEnvironment(ctx, &scratch, os.Environ())
			added := 0
			for _, a := range scratch.Accounts {
				if !hasAccount(pol, a) {
					pol.Accounts = append(pol.Accounts, a)
					added++
				}
			}
			note = "topped up from the deployment's environment with the accounts the first seed lacked"
			if added == 0 {
				// Nothing to add: record the level so the environment is not read again, and
				// change no version.
				rows := policyRow(pol, by, version)
				if err := routingpolicy.Put(ctx, routingpolicy.Platform, rows); err != nil {
					return routing.Policy{}, 0, err
				}
				return applyEnvDisabledProcessors(pol.Normal()), version, nil
			}
		}
	} else {
		seedFromEnvironment(ctx, &pol, os.Environ())
	}
	pol = pol.Normal()
	rows := policyRow(pol, by, version)
	all, err := routingpolicy.Versions(ctx, routingpolicy.Platform)
	if err != nil {
		return routing.Policy{}, 0, err
	}
	next := 1
	if len(all) > 0 {
		next = all[0].N + 1
	}
	pj, _ := json.Marshal(pol)
	if err := routingpolicy.PutVersion(ctx, routingpolicy.Version{Scope: routingpolicy.Platform, N: next, Policy: string(pj), By: "system:env-seed", Note: note}); err != nil {
		return routing.Policy{}, 0, err
	}
	rows.Version = next
	if err := routingpolicy.Put(ctx, routingpolicy.Platform, rows); err != nil {
		return routing.Policy{}, 0, err
	}
	_, _ = engine.EmitBillingEvent(webhookGuardDB(ctx), "routing.seeded", "routing", routingpolicy.Platform, "",
		map[string]interface{}{"policy": pol, "version": next, "note": note}, nil)
	return applyEnvDisabledProcessors(pol), next, nil
}

// hasAccount says pol already holds an account the same as a: the same processor and id
// (and network and asset, for a deposit account).
func hasAccount(pol routing.Policy, a routing.Account) bool {
	for _, x := range pol.Accounts {
		if x.Processor == a.Processor && x.ID == a.ID && x.Network == a.Network && x.Asset == a.Asset {
			return true
		}
	}
	return false
}

func seedLevel(rules string) int {
	var x struct {
		Level int `json:"seedLevel"`
	}
	_ = json.Unmarshal([]byte(rules), &x)
	return x.Level
}

func seeded(rules string) bool {
	var x struct {
		Seeded bool `json:"seeded"`
	}
	return json.Unmarshal([]byte(rules), &x) == nil && x.Seeded
}

func unmarkSeeded(rules string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(rules), &m) != nil {
		return rules
	}
	delete(m, "seeded")
	delete(m, "seedLevel")
	b, _ := json.Marshal(m)
	return string(b)
}

func markSeeded(rules string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(rules), &m) != nil || m == nil {
		m = map[string]json.RawMessage{}
	}
	m["seeded"] = json.RawMessage("true")
	b, _ := json.Marshal(m)
	return string(b)
}

// seedFromEnvironment reads the deployment's environment into pol. It is the ONLY place
// commerce reads any of these variables, and it runs once.
func seedFromEnvironment(ctx context.Context, pol *routing.Policy, environ []string) {
	env := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.TrimSpace(v) != "" {
			env[k] = strings.TrimSpace(v)
		}
	}
	// Processors.
	var allowed map[processor.ProcessorType]bool
	switch raw, set := env["COMMERCE_CHARGE_PROCESSORS"]; {
	case set:
		allowed = processor.ChargeNames(raw)
	case (env["STRIPE_SECRET_KEY"] != "" || env["STRIPE_TEST_SECRET_KEY"] != "") &&
		(env["SQUARE_ACCESS_TOKEN"] != "" || env["SQUARE_SANDBOX_ACCESS_TOKEN"] != "" ||
			(egress.Enabled() && (env["SQUARE_LOCATION_ID"] != "" || env["SQUARE_SANDBOX_LOCATION_ID"] != ""))):
		allowed = processor.ChargeNames("square,stripe")
	case env["STRIPE_SECRET_KEY"] != "" || env["STRIPE_TEST_SECRET_KEY"] != "":
		allowed = processor.ChargeNames("stripe")
	default:
		allowed = processor.ChargeNames("*")
	}
	for i, r := range pol.Processors {
		if processor.KnownType(r.Processor) {
			pol.Processors[i].On = allowed[processor.ProcessorType(r.Processor)]
		}
	}
	// The crypto deposit accounts.
	rpc := map[string]string{}
	for k, v := range env {
		if net, ok := strings.CutPrefix(k, "CRYPTO_DEPOSIT_RPC_"); ok {
			rpc[strings.ToLower(net)] = v
		}
	}
	mpcOn := false
	for k, v := range env {
		rest, ok := strings.CutPrefix(k, "CRYPTO_DEPOSIT_TOKEN_")
		if !ok {
			continue
		}
		us := strings.LastIndexByte(rest, '_')
		if us <= 0 {
			continue
		}
		net, asset := strings.ToLower(rest[:us]), strings.ToLower(rest[us+1:])
		a := routing.Account{Processor: string(processor.MPC), ID: net + "-" + asset, Network: net, Asset: asset, Token: v, Endpoint: rpc[net], On: true, Cards: false}
		a.Address = env["CRYPTO_DEPOSIT_ADDRESS_"+strings.ToUpper(net)]
		if n, err := parseInt(env["CRYPTO_DEPOSIT_FEE_"+strings.ToUpper(net)]); err == nil {
			a.FeeCents = n
		}
		if n, err := parseInt(env["CRYPTO_DEPOSIT_SLIPPAGE_"+strings.ToUpper(net)]); err == nil {
			a.SlippageBps = int(n)
		}
		pol.Accounts = append(pol.Accounts, a)
		mpcOn = true
	}
	if ep := env["MPC_ENDPOINT"]; ep != "" {
		a := routing.Account{Processor: string(processor.MPC), ID: "service", Endpoint: ep, On: true}
		if env["MPC_API_KEY"] != "" {
			a.SecretRef = kmsPath(ctx, "MPC_API_KEY")
		}
		if v := env["MPC_KMS_ENDPOINT"]; v != "" {
			a.Endpoints = append(a.Endpoints, routing.Named{Name: "kms", Value: v})
		}
		if v := env["MPC_ZAP_ADDR"]; v != "" {
			a.Endpoints = append(a.Endpoints, routing.Named{Name: "zap", Value: v})
		}
		if env["MPC_WEBHOOK_SECRET"] != "" {
			a.Secrets = append(a.Secrets, routing.Named{Name: "webhook", Value: kmsPath(ctx, "MPC_WEBHOOK_SECRET")})
		}
		pol.Accounts = append(pol.Accounts, a)
		mpcOn = true
	}
	if mpcOn {
		for i := range pol.Processors {
			if pol.Processors[i].Processor == string(processor.MPC) {
				pol.Processors[i].On = allowed[processor.MPC]
			}
		}
	}
	for _, mp := range processor.ManagedAccountProcessors() {
		seeded, enableProc, ok := mp.SeedAccountFromEnv(env, func(secretEnv string) string {
			return kmsFolder(ctx, secretEnv)
		})
		if !ok || seeded.SecretRef == "" {
			continue
		}
		pol.Accounts = append(pol.Accounts, routing.Account{
			Processor: string(mp.Type()),
			ID:        seeded.ID,
			Endpoint:  seeded.Endpoint,
			On:        seeded.On,
			SecretRef: seeded.SecretRef,
		})
		if enableProc {
			for i := range pol.Processors {
				if pol.Processors[i].Processor == string(mp.Type()) {
					pol.Processors[i].On = allowed[mp.Type()]
				}
			}
		}
	}
	seedProcessorAccounts(ctx, pol, env)
	dropInvalidSeeds(ctx, pol)
	// The default crypto processor an operator named leads the rails for any asset.
	if explicit := strings.ToLower(env["COMMERCE_DEFAULT_CRYPTO_PROCESSOR"]); explicit != "" {
		pol.CryptoRails = append([]routing.CryptoRoute{{Asset: "*", Processor: explicit}}, routing.DefaultCryptoRails()...)
	}
}

// takesCardsAccount says an account of this processor charges cards: the charge processors
// whose accounts the seed makes (Stripe, Square, PayPal). The cards flag is what the routing
// reads to count a processor usable, so a seeded charge account without it is unusable.
func takesCardsAccount(proc string) bool {
	switch proc {
	case "stripe", "square", "paypal":
		return true
	}
	return false
}

// dropInvalidSeeds removes from a seed the custody/exchange accounts that an admin write
// would refuse, naming each in the log, so a seeded policy always validates. Charge accounts
// stay even when their secrets do not resolve: problems reports those.
func dropInvalidSeeds(ctx context.Context, pol *routing.Policy) {
	kept := pol.Accounts[:0]
	for _, a := range pol.Accounts {
		if a.Processor == string(processor.MPC) || isManagedAccountProcessor(a.Processor) {
			if why := validateAccounts(ctx, routing.Policy{Accounts: []routing.Account{a}}); why != "" {
				log.Warn("routing seed: leaving out %s account %s: %s", a.Processor, a.ID, why)
				continue
			}
		}
		kept = append(kept, a)
	}
	pol.Accounts = kept
}

func isManagedAccountProcessor(name string) bool {
	p, err := processor.Global().Registered(processor.ProcessorType(name))
	if err != nil {
		return false
	}
	_, ok := p.(processor.ManagedAccountProcessor)
	return ok
}

// ownValue says the account already holds a value named name.
func ownValue(a routing.Account, name string) (string, bool) {
	if v := routing.Get(a.Secrets, name); v != "" {
		return v, true
	}
	if v := routing.Get(a.Settings, name); v != "" {
		return v, true
	}
	return "", false
}

func parseInt(s string) (int64, error) {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, os.ErrInvalid
		}
		n = n*10 + int64(c-'0')
	}
	if s == "" {
		return 0, os.ErrInvalid
	}
	return n, nil
}

// validateAccounts is what an account must be to be stored: a processor the policy
// names; a read endpoint that is https; a deposit table the watcher would accept (its
// addresses written the way their chain writes them, confirmations no lower than the
// network's own minimum); and a secret reference that resolves in KMS now. It says why
// not, or "".
func validateAccounts(ctx context.Context, p routing.Policy) string {
	for _, a := range p.Accounts {
		if a.Endpoint != "" {
			u, err := url.Parse(a.Endpoint)
			if err != nil || u.Scheme != "https" || u.Host == "" {
				return "accounts: " + a.Processor + " " + a.ID + " endpoint must be an https URL"
			}
		}
		for _, e := range a.Endpoints {
			if e.Name == "zap" {
				continue // a host:port or a socket path, not a URL
			}
			if u, err := url.Parse(e.Value); err != nil || u.Scheme != "https" || u.Host == "" {
				return "accounts: " + a.Processor + " " + a.ID + " endpoint " + e.Name + " must be an https URL"
			}
		}
		if a.SecretRef != "" {
			if why := resolveRef(ctx, a); why != "" {
				return "accounts: " + a.Processor + " " + a.ID + " " + why
			}
		}
		for _, sc := range a.Secrets {
			if !strings.HasPrefix(sc.Value, "/") || secrets.String(ctx, sc.Value) == "" {
				return "accounts: " + a.Processor + " " + a.ID + " secret " + sc.Name + " " + sc.Value + " does not resolve in KMS"
			}
		}
	}
	if _, err := depositwatch.AssetsFromAccounts(p.Accounts); err != nil {
		return "accounts: " + err.Error()
	}
	return ""
}

// resolveRef checks a secret reference reads a value now. A ManagedAccountProcessor
// supplies the concrete KMS paths required under its SecretRef; every other account's
// reference is the secret path itself. The value is never kept or returned.
func resolveRef(ctx context.Context, a routing.Account) string {
	if !strings.HasPrefix(a.SecretRef, "/") {
		return "secretRef must be a KMS path beginning with /"
	}
	refs := []string{a.SecretRef}
	if p, err := processor.Global().Registered(processor.ProcessorType(a.Processor)); err == nil {
		if mp, ok := p.(processor.ManagedAccountProcessor); ok {
			refs = mp.RequiredSecretRefs(a.SecretRef)
		}
	}
	for _, r := range refs {
		if secrets.String(ctx, r) == "" {
			return "secretRef " + r + " does not resolve in KMS"
		}
	}
	return ""
}

// kmsFolders are the KMS paths a deployment's processor secrets live at, from the
// universe manifests that project them: production's are synced from /commerce-secrets
// (cloud-commerce-kms-sync, cloud-stripe-kms-sync) and testnet's from /cloud
// (cloud-env-kms-sync, KMS env testnet); Hanzo's own store keeps them at its org root:
// /orgs/hanzo/commerce-secrets for production and /orgs/hanzo/cloud for testnet. The seed
// takes the folder in which the deployment's secrets resolve. Which network this is is the host's KMS reader's
// concern; the path a secret is at is the one that resolves for it.
var kmsFolders = []string{"/commerce-secrets", "/orgs/hanzo/commerce-secrets", "/orgs/hanzo/cloud", "/cloud"}

// kmsRoot is the network's secret root: the first of kmsFolders in which any secret this
// deployment knows of (every processor's, MPC's, or managed custody/exchange accounts')
// resolves. Every ref of a seed is derived from it, so one unreadable or unsealed secret
// cannot land in another network's folder.
func kmsRoot(ctx context.Context) string {
	names := []string{"MPC_API_KEY"}
	for _, mp := range processor.ManagedAccountProcessors() {
		names = append(names, mp.SeedSecretEnvNames()...)
	}
	for _, sp := range processor.Seeds {
		for _, f := range sp.Fields {
			if f.Secret {
				names = append(names, f.Envs...)
			}
		}
	}
	for _, f := range kmsFolders {
		for _, n := range names {
			if secrets.String(ctx, f+"/"+n) != "" {
				return f
			}
		}
	}
	return ""
}

// kmsFolder is the folder holding name for this deployment: where it resolves, else the
// network's root, else the first of kmsFolders (the secret is then not found, and problems say so).
func kmsFolder(ctx context.Context, name string) string {
	for _, f := range kmsFolders {
		if secrets.String(ctx, f+"/"+name) != "" {
			return f
		}
	}
	if root := kmsRoot(ctx); root != "" {
		return root
	}
	log.Warn("routing seed: %s resolves in none of %v; the account will name %s/%s", name, kmsFolders, kmsFolders[0], name)
	return kmsFolders[0]
}

// kmsPath is the path name is at for this deployment.
func kmsPath(ctx context.Context, name string) string { return kmsFolder(ctx, name) + "/" + name }

// seedProcessorAccounts adds an account for every processor the environment configured
// (processor.Seeds): the plain values as settings, and for each secret the KMS path it
// lives at (/commerce-secrets/<NAME>), never the value. An account is made only if one of
// its values was set; Square and PayPal's live and sandbox sets both survive, and the one
// the environment named is marked as the deployment's.
func seedProcessorAccounts(ctx context.Context, pol *routing.Policy, env map[string]string) {
	for _, sp := range processor.Seeds {
		a := routing.Account{Processor: sp.Processor, ID: sp.ID, On: true}
		for _, f := range sp.Fields {
			for _, name := range f.Envs {
				v := env[name]
				if v == "" {
					continue
				}
				if f.Secret {
					a.Secrets = append(a.Secrets, routing.Named{Name: f.Name, Value: kmsPath(ctx, name)})
				} else {
					a.Settings = append(a.Settings, routing.Named{Name: f.Name, Value: v})
				}
				break
			}
		}
		if len(a.Secrets)+len(a.Settings) == 0 {
			continue
		}
		for _, f := range sp.Shared {
			if !sp.SharedAllowed(env) {
				break
			}
			if _, own := ownValue(a, f.Name); own {
				continue
			}
			for _, name := range f.Envs {
				v := env[name]
				if v == "" {
					continue
				}
				if f.Secret {
					a.Secrets = append(a.Secrets, routing.Named{Name: f.Name, Value: kmsPath(ctx, name)})
				} else {
					a.Settings = append(a.Settings, routing.Named{Name: f.Name, Value: v})
				}
				break
			}
		}
		a.Cards = takesCardsAccount(sp.Processor)
		if sp.Deploys(env) {
			a.Settings = append(a.Settings, routing.Named{Name: "deployment", Value: "true"})
		}
		pol.Accounts = append(pol.Accounts, a)
	}
	// Apply any provider-specific account setting overrides declared by ManagedAccountProcessors.
	for _, mp := range processor.ManagedAccountProcessors() {
		seeded, _, ok := mp.SeedAccountFromEnv(env, nil)
		if !ok || len(seeded.Settings) == 0 {
			continue
		}
		procName := string(mp.Type())
		found := false
		for i := range pol.Accounts {
			if pol.Accounts[i].Processor == procName && pol.Accounts[i].ID == seeded.ID {
				for k, v := range seeded.Settings {
					pol.Accounts[i].Settings = append(pol.Accounts[i].Settings, routing.Named{Name: k, Value: v})
				}
				found = true
			}
		}
		if !found {
			var settings []routing.Named
			for k, v := range seeded.Settings {
				settings = append(settings, routing.Named{Name: k, Value: v})
			}
			pol.Accounts = append(pol.Accounts, routing.Account{
				Processor: procName,
				ID:        seeded.ID,
				On:        true,
				Settings:  settings,
			})
		}
	}
}
