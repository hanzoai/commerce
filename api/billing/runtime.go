package billing

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hanzo.ai/commerce/billing/depositledger"
	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/routingpolicy"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/routing"
	"hanzo.ai/commerce/secrets"
	"hanzo.ai/commerce/thirdparty/egress"
	"hanzo.ai/commerce/thirdparty/mpc"
)

// BOOTSTRAP EXCEPTION. The environment is read before the policy store exists, and only for
// what is needed to open it and reach KMS: the store's location (COMMERCE_DATA_DIR,
// COMMERCE_BASE_URL, COMMERCE_BASE_AUX, store.FromEnv) and the KMS client the host builds
// (cmd/commerce/kms.go). Nothing about a processor, a deposit rail or a credential is read
// from the environment after the first run seeded the policy (seedRuntime).
//
// The platform routing policy is the one place the processors commerce charges with,
// and the deposit accounts it watches, are configured. It is applied to what runs the
// moment it is written on this replica, and picked up by the others on a short refresh:
// no restart, no environment.

// runtimeRefresh is how often a replica rereads the platform policy to learn of a change
// another replica made.
const runtimeRefresh = 15 * time.Second

type runtimeBarrier struct {
	once sync.Once
	done chan struct{}
}

func newRuntimeBarrier() *runtimeBarrier {
	return &runtimeBarrier{done: make(chan struct{})}
}

func (b *runtimeBarrier) markReady() {
	b.once.Do(func() { close(b.done) })
}

func (b *runtimeBarrier) wait(ctx context.Context) error {
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var (
	// applied is the policy the processors are charging under now.
	applied atomic.Pointer[routing.Policy]
	// appliedVersion is the version of the platform policy last applied, so an unchanged
	// policy is not reapplied on every refresh.
	appliedVersion atomic.Int64
	// runtimeGen orders synchronous applyRuntime calls against async boot hydration so
	// a slow boot goroutine can never clobber a newer admin policy write.
	runtimeGen atomic.Uint64
	// runtimeReady is closed once the initial background KMS hydration + deposit-watcher
	// apply kicked off by InstallRuntime completes. Charge and deposit requests await it
	// via WaitRuntimeReady so Embed() never blocks on KMS round-trips.
	runtimeReady atomic.Pointer[runtimeBarrier]
	runtimeMu    sync.Mutex

	// getRoutingPolicy is the policy lookup seam (default routingpolicy.Get) so tests
	// can verify single-read boot behavior without mocking the store.
	getRoutingPolicy = routingpolicy.Get
)

// WaitRuntimeReady blocks until the background KMS secret hydration and deposit-watcher
// setup launched by InstallRuntime finishes, or until ctx is canceled. Returns nil
// immediately when InstallRuntime has not been called or hydration has already finished.
func WaitRuntimeReady(ctx context.Context) error {
	b := runtimeReady.Load()
	if b == nil {
		return nil
	}
	return b.wait(ctx)
}

func init() {
	processor.SetHardDisabledPolicy(envDisabledProcessors)
}

func envDisabledProcessors() map[processor.ProcessorType]bool {
	raw := strings.TrimSpace(os.Getenv("COMMERCE_DISABLED_PROCESSORS"))
	if raw == "" {
		return nil
	}
	return processor.ChargeNames(raw)
}

// chargeFromPolicy is the processor charge policy for a routing policy: the processors
// it lists as on. The crypto rail's own switch is not a processor.
func chargeFromPolicy(p routing.Policy) map[processor.ProcessorType]bool {
	allowed := map[processor.ProcessorType]bool{}
	for _, r := range p.Processors {
		t := processor.ProcessorType(r.Processor)
		if r.On && processor.KnownType(r.Processor) && !processor.DisabledByEnv(t) {
			allowed[t] = true
		}
	}
	return allowed
}

// InstallRuntime makes the platform policy what the processors charge under and the
// deposit watcher watches, and is called once at boot after the store is up. A store that
// has never held the policy is seeded once from the environment it was configured with
// (seedRuntime), and the environment is not read again.
//
// The policy and processor charge policy are published immediately so Embed() does not
// block on KMS round-trips; KMS secret hydration, deposit-watcher setup, and startup
// problem reporting run in an immediate background goroutine behind WaitRuntimeReady.
func InstallRuntime(ctx context.Context) error {
	pol, version, err := seedRuntime(ctx)
	if err != nil {
		return err
	}

	b := newRuntimeBarrier()
	runtimeMu.Lock()
	applied.Store(&pol)
	appliedVersion.Store(int64(version))
	gen := runtimeGen.Add(1)
	runtimeReady.Store(b)
	runtimeMu.Unlock()

	processor.SetChargePolicy(func() map[processor.ProcessorType]bool {
		if p := applied.Load(); p != nil {
			return chargeFromPolicy(*p)
		}
		return map[processor.ProcessorType]bool{}
	})

	bgCtx := context.WithoutCancel(ctx)
	go func() {
		defer b.markReady()
		if applyRuntimeForGen(bgCtx, pol, version, gen) && runtimeGen.Load() == gen {
			reportUnchargeableOnChange(bgCtx, pol)
		}
	}()
	return nil
}

// requiredFields are what an account must hold, resolved, for its processor to charge: the
// secrets are read from KMS and the settings must be non-empty.
var requiredFields = map[string]struct{ secrets, settings []string }{
	"stripe":            {secrets: []string{"secretKey"}},
	"square":            {secrets: []string{"accessToken"}, settings: []string{"locationId"}},
	"paypal":            {secrets: []string{"clientSecret"}, settings: []string{"clientId"}},
	"moonpay":           {secrets: []string{"apiKey", "secretKey"}},
	"opennode":          {secrets: []string{"apiKey"}},
	"bitpay":            {secrets: []string{"apiToken"}},
	"coinbase_commerce": {secrets: []string{"apiKey"}},
	"solanapay":         {settings: []string{"recipient"}},
}

// accountReasons says why an account cannot charge, one reason per secret that does not
// resolve (named by its path and why, never its value) and per setting that is empty;
// empty when it can.
func accountReasons(ctx context.Context, a routing.Account) []string {
	return accountReasonsWith(func(ref string) string { return secrets.Diagnose(ctx, ref) }, a)
}

func accountReasonsWith(diagnose func(string) string, a routing.Account) []string {
	req := requiredFields[a.Processor]
	var why []string
	for _, name := range req.secrets {
		if a.Processor == "square" && name == "accessToken" && egress.Enabled() {
			continue
		}
		ref := routing.Get(a.Secrets, name)
		if ref == "" {
			why = append(why, "secret "+name+" has no KMS path")
			continue
		}
		if d := diagnose(ref); d != "" {
			why = append(why, "secret "+name+" at "+ref+": "+d)
		}
	}
	for _, name := range req.settings {
		if strings.TrimSpace(routing.Get(a.Settings, name)) == "" {
			why = append(why, "setting "+name+" is empty")
		}
	}
	return why
}

// chargeProblems says what keeps the policy from charging as it runs, by what RESOLVES and
// not by what is listed: each processor that is on and charges through an account
// (Stripe, Square, PayPal, ...) and has no account whose required secrets read from KMS and
// whose required settings are set, with each reason; and, when that is true of every one of
// them, that nothing can charge a card.
func chargeProblems(ctx context.Context, pol routing.Policy) []string {
	return chargeProblemsWith(func(ref string) string { return secrets.Diagnose(ctx, ref) }, pol)
}

func chargeProblemsWith(diagnose func(string) string, pol routing.Policy) []string {
	var problems []string
	on, ready := 0, 0
	for _, r := range pol.Processors {
		if !r.On || processor.DisabledByEnv(processor.ProcessorType(r.Processor)) {
			continue
		}
		if _, needs := requiredFields[r.Processor]; !needs {
			continue
		}
		on++
		var reasons []string
		usable := false
		any := false
		for _, a := range pol.Accounts {
			if a.Processor != r.Processor || !a.On || a.Network != "" {
				continue
			}
			any = true
			why := accountReasonsWith(diagnose, a)
			if takesCardsAccount(a.Processor) && !a.Cards {
				why = append(why, "takes no cards")
			}
			if len(why) == 0 {
				usable = true
				break
			}
			for _, w := range why {
				reasons = append(reasons, "account "+a.ID+" "+w)
			}
		}
		switch {
		case usable:
			ready++
		case !any:
			problems = append(problems, r.Processor+" is on and holds no account to charge with")
		default:
			problems = append(problems, r.Processor+" is on and no account of it is able to charge (unchargeable): "+strings.Join(reasons, "; "))
		}
	}
	if on > 0 && ready == 0 {
		problems = append(problems, "no processor that is on can charge: nothing can charge a card")
	}
	return problems
}

// settlementFields are the secrets a processor needs to CONFIRM a payment it took (its webhook
// signature): without one the money can be taken but credits cannot be confirmed.
var settlementFields = map[string][]string{
	"stripe": {"webhook"},
	"square": {"webhookSignature"},
}

// settlementPrefix marks a problem of the settlement kind, distinct from an unchargeable one.
const settlementPrefix = "settlement: "

// settlementProblems says, for each on-processor that can charge, which settlement secret does
// not resolve, with the ref and why. It never makes the processor unavailable: charging still
// works, so these do not count in canCharge and do not raise routing.unchargeable.
func settlementProblems(ctx context.Context, pol routing.Policy) []string {
	return settlementProblemsWith(func(ref string) string { return secrets.Diagnose(ctx, ref) }, pol)
}

func settlementProblemsWith(diagnose func(string) string, pol routing.Policy) []string {
	var out []string
	for _, r := range pol.Processors {
		if !r.On || processor.DisabledByEnv(processor.ProcessorType(r.Processor)) {
			continue
		}
		hasLiveDeployment := false
		for _, a := range pol.Accounts {
			if a.Processor == r.Processor && a.On && a.Network == "" && a.ID != "sandbox" && a.ID != "test" && routing.Get(a.Settings, "deployment") == "true" {
				hasLiveDeployment = true
				break
			}
		}
		for _, a := range pol.Accounts {
			if a.Processor != r.Processor || !a.On || a.Network != "" || len(accountReasonsWith(diagnose, a)) > 0 {
				continue
			}
			ancillaryTest := hasLiveDeployment && (a.ID == "sandbox" || a.ID == "test") && routing.Get(a.Settings, "deployment") != "true"
			for _, name := range settlementFields[a.Processor] {
				ref := routing.Get(a.Secrets, name)
				if ref == "" {
					if ancillaryTest {
						continue
					}
					out = append(out, settlementPrefix+a.Processor+" account "+a.ID+" has no KMS path for "+name+": charges are taken but credits cannot be confirmed")
				} else if d := diagnose(ref); d != "" {
					out = append(out, settlementPrefix+a.Processor+" account "+a.ID+" "+name+" at "+ref+": "+d+": charges are taken but credits cannot be confirmed")
				}
			}
		}
	}
	return out
}

// canCharge says some processor that is on has an account that resolves.
func canCharge(ctx context.Context, pol routing.Policy) bool {
	for _, p := range chargeProblems(ctx, pol) {
		if strings.HasPrefix(p, "no processor that is on can charge") {
			return false
		}
	}
	return true
}

// reportUnchargeable says so, loudly, when the platform policy as it runs has a processor
// on and no account for it: an alarm in the log and an event, never a silent boot.
var lastProblems atomic.Value // string

// reportUnchargeableOnChange reports when the set of problems differs from the last one
// reported, and says so once it clears. Returns true when any charge problem is active.
func reportUnchargeableOnChange(ctx context.Context, pol routing.Policy) bool {
	cache := map[string]string{}
	diagnose := func(ref string) string {
		if d, ok := cache[ref]; ok {
			return d
		}
		d := secrets.Diagnose(ctx, ref)
		cache[ref] = d
		return d
	}
	problems := chargeProblemsWith(diagnose, pol)
	sp := settlementProblemsWith(diagnose, pol)
	all := make([]string, 0, len(problems)+len(sp))
	all = append(all, problems...)
	all = append(all, sp...)
	now := strings.Join(all, "\n")
	if prev, _ := lastProblems.Load().(string); prev == now {
		return len(problems) > 0
	}
	lastProblems.Store(now)
	if now == "" {
		log.Info("routing: the platform policy can charge as configured again")
		return false
	}
	reportUnchargeable(ctx, problems, sp)
	return len(problems) > 0
}

func reportUnchargeable(ctx context.Context, problems, sp []string) {
	if len(sp) > 0 {
		log.Error("ALARM: the platform routing policy cannot confirm what it charges: %s", strings.Join(sp, "; "))
		_, _ = engine.EmitBillingEvent(webhookGuardDB(ctx), "routing.unsettleable", "routing", routingpolicy.Platform, "",
			map[string]interface{}{"problems": sp}, nil)
	}
	if len(problems) == 0 {
		return
	}
	log.Error("ALARM: the platform routing policy cannot charge as configured: %s", strings.Join(problems, "; "))
	_, _ = engine.EmitBillingEvent(webhookGuardDB(ctx), "routing.unchargeable", "routing", routingpolicy.Platform, "",
		map[string]interface{}{"problems": problems}, nil)
}

// applyRuntime puts pol under the processors and the watcher. A deposit table that does
// not hold is refused and the previous one keeps running; the charge policy still moves,
// so a switch-off is never held back by an unrelated bad account.
func applyRuntime(ctx context.Context, pol routing.Policy, version int) error {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	runtimeGen.Add(1)
	return applyRuntimeLocked(ctx, pol, version)
}

// applyRuntimeForGen applies pol only if no newer InstallRuntime or applyRuntime has
// superseded gen, preventing stale async boot hydration from clobbering a live policy write.
func applyRuntimeForGen(ctx context.Context, pol routing.Policy, version int, gen uint64) bool {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	if runtimeGen.Load() != gen {
		return false
	}
	_ = applyRuntimeLocked(ctx, pol, version)
	return true
}

func applyRuntimeLocked(ctx context.Context, pol routing.Policy, version int) error {
	applied.Store(&pol)
	appliedVersion.Store(int64(version))
	var first error
	if svc := depositledger.Default(); svc != nil {
		if err := svc.Apply(ctx, pol.Accounts); err != nil {
			log.Error("routing: the deposit accounts were not applied, the previous ones keep running: %v", err)
			first = err
		}
	}
	applyAccounts(ctx, pol)
	configureMPC(ctx, pol)
	configureManagedAccounts(ctx, pol)
	return first
}

// accountedProcessors are the processors given accounts by the last apply, so a processor
// whose accounts were all removed is cleared.
var accountedProcessors []processor.ProcessorType

// applyAccounts gives each processor its accounts from the policy: every account that is on
// and is not a deposit account (no network), with its settings and its secrets read from
// KMS now. The processors read their configuration from these and from nothing else.
func applyAccounts(ctx context.Context, pol routing.Policy) {
	by := map[processor.ProcessorType][]processor.Account{}
	for _, a := range pol.Accounts {
		if !a.On || a.Network != "" || a.Processor == "" || processor.DisabledByEnv(processor.ProcessorType(a.Processor)) {
			continue
		}
		acct := processor.Account{ID: a.ID, Settings: map[string]string{}, Secrets: map[string]string{}}
		for _, n := range a.Settings {
			acct.Settings[n.Name] = n.Value
		}
		for _, n := range a.Secrets {
			acct.Secrets[n.Name] = secrets.String(ctx, n.Value)
		}
		by[processor.ProcessorType(a.Processor)] = append(by[processor.ProcessorType(a.Processor)], acct)
	}
	for _, t := range accountedProcessors {
		if _, still := by[t]; !still {
			processor.SetAccounts(t, nil)
		}
	}
	accountedProcessors = accountedProcessors[:0]
	for t, accts := range by {
		processor.SetAccounts(t, accts)
		accountedProcessors = append(accountedProcessors, t)
	}
}

// configureMPC points the mpc rail at the policy's mpc service account (the one with no
// network): its endpoint, and the API key at its secret reference. No such account on
// turns the rail off.
func configureMPC(ctx context.Context, pol routing.Policy) {
	p, err := processor.Global().Registered(processor.MPC)
	if err != nil {
		return
	}
	c, ok := p.(interface{ Configure(mpc.Settings) })
	if !ok {
		return
	}
	for _, a := range pol.Accounts {
		if a.Processor == string(processor.MPC) && a.On && a.Network == "" && a.Endpoint != "" {
			st := mpc.Settings{Endpoint: a.Endpoint, KMSEndpoint: routing.Get(a.Endpoints, "kms"), ZAPAddress: routing.Get(a.Endpoints, "zap")}
			if a.SecretRef != "" {
				st.APIKey = secrets.String(ctx, a.SecretRef)
			}
			if ref := routing.Get(a.Secrets, "webhook"); ref != "" {
				st.WebhookSecret = secrets.String(ctx, ref)
			}
			c.Configure(st)
			return
		}
	}
	c.Configure(mpc.Settings{})
}

// configureManagedAccounts configures each registered ManagedAccountProcessor from
// its active account in pol.Accounts, or clears it when no account for it is on.
func configureManagedAccounts(ctx context.Context, pol routing.Policy) {
	for _, mp := range processor.ManagedAccountProcessors() {
		name := string(mp.Type())
		configured := false
		for _, a := range pol.Accounts {
			if a.Processor == name && a.On && a.SecretRef != "" {
				mp.ConfigureAccount(ctx, a.Endpoint, a.SecretRef, secrets.String)
				configured = true
				break
			}
		}
		if !configured {
			mp.ClearAccount()
		}
	}
}

// StartRuntimeRefresh rereads the platform policy every runtimeRefresh and applies it
// when its version moved, until stop is called.
func StartRuntimeRefresh() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// While anything fails to read, retry on a backoff (1s doubling to runtimeRefresh) so one
		// failed read at boot does not stick; healthy, read every runtimeRefresh.
		wait := time.Second
		t := time.NewTimer(wait)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				next := runtimeRefresh
				pol, v, err := ReadRoutingVersioned(ctx, "")
				if err != nil {
					log.Warn("routing: the platform policy could not be reread: %v", err)
					t.Reset(runtimeRefresh)
					continue
				}
				if int64(v) != appliedVersion.Load() {
					_ = applyRuntime(ctx, pol, v)
				} else {
					// Same policy: read its secrets again, so a secret sealed in KMS after boot
					// (or rotated) reaches the processors without a restart.
					runtimeMu.Lock()
					applyAccounts(ctx, pol)
					configureMPC(ctx, pol)
					configureManagedAccounts(ctx, pol)
					runtimeMu.Unlock()
				}
				if reportUnchargeableOnChange(ctx, pol) {
					if wait *= 2; wait > runtimeRefresh {
						wait = runtimeRefresh
					}
					next = wait
				} else {
					wait = time.Second
				}
				t.Reset(next)
			}
		}
	}()
	return cancel
}
