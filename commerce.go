// Package commerce provides the main application framework for Hanzo Commerce.
//
// Commerce is a multi-org e-commerce platform that runs as a standalone
// binary with embedded SQLite for per-user/org data and optional analytics
// via Datastore.
//
// Architecture:
//
//	┌─────────────────────────────────────────────────────────────┐
//	│                     Commerce App                            │
//	├─────────────────────────────────────────────────────────────┤
//	│  HTTP Server (Gin)  │  Hooks System  │  Background Tasks    │
//	├─────────────────────────────────────────────────────────────┤
//	│  User SQLite        │  Org SQLite    │  Analytics (CH)      │
//	│  + sqlite-vec       │  + sqlite-vec  │  (parallel queries)  │
//	└─────────────────────────────────────────────────────────────┘
package commerce

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"zap-proto.io/zip"

	commerceDatastore "hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/events"
	"hanzo.ai/commerce/hooks"
	"hanzo.ai/commerce/infra"
	orgModel "hanzo.ai/commerce/models/organization"
	planModel "hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/types/currency"
	commercestore "hanzo.ai/commerce/store"
	"hanzo.ai/commerce/types"
)

// Version, GitCommit, and BuildTime are set via -ldflags at build time.
// Version's default is the source-of-record release; CI overrides it with
// the immutable image tag (-X github.com/hanzoai/commerce.Version=<tag>) so
// the running binary's /healthz version always equals its deployed tag.
var (
	// stopRuntime ends the platform policy refresh started with the serving entry points.
	stopRuntime func()
	Version     = "1.49.43"
	GitCommit   = "dev"
	BuildTime   = "unknown"
)

// Config holds application configuration
type Config struct {
	// DataDir is the base directory for all data
	DataDir string

	// MasterKey is the 32-byte at-rest encryption master key supplied by an
	// EMBEDDER (EmbedConfig.MasterKey). nil ⇒ COMMERCE_KMS_MASTER_KEY decides,
	// which is the standalone path.
	MasterKey []byte

	// Seam, when set, is where every org's store lives (EmbedConfig.Seam). It
	// replaces SQL_URL and the per-org files commerce would open itself.
	Seam db.Seam

	// Base, when set, places the Base commerce keeps its cache and its settings in
	// (EmbedConfig.Base): its two databases and its files.
	Base commercestore.Host

	// Dev enables development mode
	Dev bool

	// RequireIdentity makes the identity boundary (auth.Gin) reject any
	// request that arrives without X-Org-Id/X-User-Id. Sourced from
	// COMMERCED_REQUIRE_IDENTITY. It is OFF by default and MUST stay off
	// wherever the cloud-api -> commerce per-org billing path runs: that
	// path authenticates with a Bearer service token + X-Org-Id and
	// carries NO X-Org-Id, so a require-identity gate would 401 the money
	// path. The anti-spoofing boundary is EdgeAuth (always mounted), not
	// this gate.
	RequireIdentity bool

	// Secret for encryption and sessions
	Secret string
	// PublicURL is where this server is reached from outside.
	PublicURL string

	// HTTP server address
	HTTPAddr string

	// HTTPS server address (optional)
	HTTPSAddr string

	// TLS certificate paths
	TLSCert string
	TLSKey  string

	// CORS allowed origins
	AllowedOrigins []string

	// SharedApp, when non-nil, is the host binary's zip app — the NATIVE
	// co-residence contract (HIP-0106): Bootstrap registers commerce's routes
	// directly on it (one router, one specificity space) and setupRoutes
	// skips the standalone-only surfaces (/healthz, legacy /admin SPA, the
	// checkout SPA catch-all). Serve refuses — the host listens.
	SharedApp *zip.App

	// Database configuration
	Database db.Config

	// Analytics collector endpoint (optional)
	AnalyticsEndpoint string

	// Analytics DSN (optional, for direct Datastore queries)
	DatastoreDSN string

	// Infrastructure configuration
	Infra infra.Config

	// Query timeout
	QueryTimeout time.Duration

	// IAM configuration for Hanzo IAM (hanzo.ai) JWT validation
	IAM struct {
		Enabled           bool     `json:"enabled"`
		Issuer            string   `json:"issuer"`
		ClientID          string   `json:"clientId"`
		ClientSecret      string   `json:"clientSecret"`
		AcceptedAudiences []string `json:"acceptedAudiences"`
		AcceptedIssuers   []string `json:"acceptedIssuers"`
		JwksURI           string   `json:"jwksUri"`
	} `json:"iam"`
}

// DefaultConfig returns the default configuration
func DefaultConfig() *Config {
	cfg := &Config{
		DataDir:           getEnv("COMMERCE_DIR", "./commerce_data"),
		Dev:               getEnv("COMMERCE_DEV", "false") == "true",
		RequireIdentity:   getEnv("COMMERCED_REQUIRE_IDENTITY", "false") == "true",
		Secret:            getEnv("COMMERCE_SECRET", "change-me-in-production"),
		PublicURL:         getEnv("HANZO_API_BASE_URL", ""),
		HTTPAddr:          getEnv("COMMERCE_HTTP", "127.0.0.1:8090"),
		AllowedOrigins:    []string{"*"},
		AnalyticsEndpoint: getEnv("ANALYTICS_ENDPOINT", ""),
		DatastoreDSN:      getEnv("DATASTORE_URL", ""),
		Infra:             *infraConfigFromEnv(),
		QueryTimeout:      30 * time.Second,
	}

	cfg.IAM.Enabled = getEnv("IAM_ENABLED", "true") == "true"
	cfg.IAM.Issuer = getEnv("IAM_ISSUER", "https://hanzo.ai")
	cfg.IAM.ClientID = getEnv("IAM_CLIENT_ID", "")
	cfg.IAM.ClientSecret = getEnv("IAM_CLIENT_SECRET", "")
	if accepted := getEnv("IAM_ACCEPTED_AUDIENCES", ""); accepted != "" {
		cfg.IAM.AcceptedAudiences = strings.Split(accepted, ",")
	}
	if issuers := getEnv("IAM_ACCEPTED_ISSUERS", ""); issuers != "" {
		cfg.IAM.AcceptedIssuers = strings.Split(issuers, ",")
	} else if cfg.IAM.Issuer == "https://hanzo.ai" {
		cfg.IAM.AcceptedIssuers = []string{"https://iam.hanzo.ai"}
	}
	cfg.IAM.JwksURI = getEnv("IAM_JWKS_URI", "")

	return cfg
}

// infraConfigFromEnv loads infrastructure config from environment.
//
// Env vars (generic, no implementation leakage):
//
//	KV_PREFIX     = optional key namespace (cache is hanzo/base, embedded)
//	S3_URL        = s3://key:secret@host:9000/bucket
//	S3_ENDPOINT   = host:9000  (with S3_ACCESS_KEY, S3_SECRET_KEY, S3_BUCKET)
//	DATASTORE_URL = datastore://host:9000/db
//	SQL_URL       = postgresql://user:pass@host:5432/db
//	VECTOR_URL    = qdrant://host:6333
//	SEARCH_URL    = http://host:7700
//	PUBSUB_URL    = nats://host:4222
//	TASKS_URL     = temporal://host:7233/namespace
func infraConfigFromEnv() *infra.Config {
	cfg := infra.DefaultConfig()

	// KV (hanzo/base, per-org/user SQLite). The cache is always available —
	// base is an embedded store, not an external service. DataDir/DataDSN are
	// resolved against the commerce store at bootstrap (commerce.go wires the
	// shared store), so env wiring here only sets an optional key namespace.
	cfg.KV.Enabled = true
	cfg.KV.KeyPrefix = getEnv("KV_PREFIX", "")

	// Vector (Qdrant)
	if vectorURL := getEnv("VECTOR_URL", ""); vectorURL != "" {
		if parsed, err := url.Parse(vectorURL); err == nil {
			cfg.Vector.Enabled = true
			host := parsed.Hostname()
			cfg.Vector.Host = host
			if p := parsed.Port(); p != "" {
				if port, err := strconv.Atoi(p); err == nil {
					cfg.Vector.Port = port
				}
			}
			if parsed.User != nil {
				cfg.Vector.APIKey = parsed.User.Username()
			}
		}
	}

	// Storage (S3-compatible)
	if s3URL := getEnv("S3_URL", ""); s3URL != "" {
		if parsed, err := url.Parse(s3URL); err == nil {
			cfg.Storage.Enabled = true
			cfg.Storage.Endpoint = parsed.Host
			if parsed.User != nil {
				cfg.Storage.AccessKey = parsed.User.Username()
				if pwd, ok := parsed.User.Password(); ok {
					cfg.Storage.SecretKey = pwd
				}
			}
			if bucket := strings.TrimPrefix(parsed.Path, "/"); bucket != "" {
				cfg.Storage.Bucket = bucket
			}
			cfg.Storage.UseSSL = parsed.Scheme == "s3s" || parsed.Query().Get("ssl") == "true"
			cfg.Storage.PublicBaseURL = getEnv("S3_PUBLIC_URL", "")
		}
	} else if endpoint := getEnv("S3_ENDPOINT", ""); endpoint != "" {
		cfg.Storage.Enabled = true
		cfg.Storage.Endpoint = endpoint
		cfg.Storage.AccessKey = getEnv("S3_ACCESS_KEY", "")
		cfg.Storage.SecretKey = getEnv("S3_SECRET_KEY", "")
		cfg.Storage.Bucket = getEnv("S3_BUCKET", "commerce")
		cfg.Storage.UseSSL = getEnv("S3_USE_SSL", "false") == "true"
		cfg.Storage.PublicBaseURL = getEnv("S3_PUBLIC_URL", "")
	}

	// Search (Meilisearch)
	if searchURL := getEnv("SEARCH_URL", ""); searchURL != "" {
		cfg.Search.Enabled = true
		cfg.Search.Host = searchURL
		if parsed, err := url.Parse(searchURL); err == nil {
			if parsed.User != nil {
				cfg.Search.APIKey = parsed.User.Username()
			}
		}
	}

	// PubSub (NATS)
	if pubsubURL := getEnv("PUBSUB_URL", ""); pubsubURL != "" {
		cfg.PubSub.Enabled = true
		cfg.PubSub.URL = pubsubURL
		if parsed, err := url.Parse(pubsubURL); err == nil {
			if parsed.User != nil {
				cfg.PubSub.Token = parsed.User.Username()
			}
		}
		cfg.PubSub.EnableJetStream = getEnv("PUBSUB_JETSTREAM", "true") == "true"
	}

	return cfg
}

// App is the main Commerce application
type App struct {
	config *Config

	// Root command
	RootCmd *cobra.Command

	// Database manager
	DB *db.Manager

	// Infrastructure manager
	Infra *infra.Manager

	// Hook system
	Hooks *hooks.Registry

	// Events client (sends to analytics-collector via HTTP)
	Events *events.Client

	// Publisher sends commerce events to NATS/JetStream
	Publisher *events.Publisher

	// ZAP node for inter-service vector operations
	ZAP *infra.ZAPNode

	// HTTP router — the native zip app (zap-proto/fiber underneath).
	Router *zip.App

	// CommerceStore is the hanzo/base-backed persistence seam. When set it
	// provides the authoritative orgs + hostname-claims collections;
	// handlers that have migrated off the legacy resolver use this directly.
	// Initialized in Bootstrap from COMMERCE_DATA_DIR / COMMERCE_BASE_URL.
	CommerceStore *commercestore.Store

	// Shutdown handling
	shutdownOnce sync.Once
	shutdownCh   chan struct{}

	// State
	bootstrapped bool
	mu           sync.RWMutex
}

// New creates a new Commerce application with default configuration
func New() *App {
	return NewWithConfig(DefaultConfig())
}

// NewWithConfig creates a new Commerce application with the given configuration
func NewWithConfig(config *Config) *App {
	app := &App{
		config:     config,
		Hooks:      hooks.NewRegistry(),
		shutdownCh: make(chan struct{}),
	}

	// Set Gin mode

	// Initialize CLI
	app.initCLI()

	return app
}

// initCLI sets up the cobra command structure
func (app *App) initCLI() {
	app.RootCmd = &cobra.Command{
		Use:     "commerce",
		Short:   "Hanzo Commerce - Multi-org e-commerce platform",
		Version: Version,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// Skip bootstrap for help/version
			if cmd.Name() == "help" || cmd.Name() == "version" {
				return nil
			}
			return app.Bootstrap()
		},
	}

	// Global flags
	app.RootCmd.PersistentFlags().StringVar(&app.config.DataDir, "dir", app.config.DataDir, "Data directory")
	app.RootCmd.PersistentFlags().BoolVar(&app.config.Dev, "dev", app.config.Dev, "Enable development mode")
	app.RootCmd.PersistentFlags().StringVar(&app.config.Secret, "secret", app.config.Secret, "Encryption secret")

	// Add commands
	app.RootCmd.AddCommand(app.newServeCmd())
	app.RootCmd.AddCommand(app.newAdminCmd())
	app.RootCmd.AddCommand(app.newSeedCmd())
}

// newServeCmd creates the serve command
func (app *App) newServeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve [address]",
		Short: "Start the Commerce server",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				app.config.HTTPAddr = args[0]
			}
			return app.Serve()
		},
	}

	cmd.Flags().StringSliceVar(&app.config.AllowedOrigins, "origins", app.config.AllowedOrigins, "CORS allowed origins")
	cmd.Flags().StringVar(&app.config.HTTPSAddr, "https", "", "HTTPS address")
	cmd.Flags().StringVar(&app.config.TLSCert, "cert", "", "TLS certificate path")
	cmd.Flags().StringVar(&app.config.TLSKey, "key", "", "TLS key path")

	return cmd
}

// newAdminCmd creates the admin command
func (app *App) newAdminCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "admin",
		Short: "Admin user management",
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "create [email]",
		Short: "Create an admin user",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			email := args[0]
			fmt.Printf("Creating admin user: %s\n", email)
			// TODO: Implement admin creation
			return nil
		},
	})

	return cmd
}

// newSeedCmd creates the seed command for bootstrapping organizations and plans
func (app *App) newSeedCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "seed [org-name]",
		Short: "Seed organization and plans for a service",
		Long:  "Bootstrap an organization with API tokens and subscription plans.\nDefault org: bootnode",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orgName := "bootnode"
			if len(args) > 0 {
				orgName = args[0]
			}
			return app.seedOrganization(orgName)
		},
	}
	return cmd
}

func (app *App) seedOrganization(orgName string) error {
	ctx := context.Background()
	ds := commerceDatastore.New(ctx)

	// Create or get organization
	org := orgModel.New(ds)
	org.Name = orgName
	org.GetOrCreate("Name=", org.Name)
	org.FullName = orgName + " Platform"
	org.Enabled = true
	org.AddDefaultTokens()

	org.MustPut()

	// Get the test-secret-key token for API access
	tok, err := org.GetTokenByName("test-secret-key")
	if err != nil {
		return fmt.Errorf("failed to get API token: %w", err)
	}

	fmt.Printf("Organization: %s (ID: %s)\n", org.Name, org.Id())
	fmt.Printf("API Key (test): %s\n", tok.String)

	liveTok, err := org.GetTokenByName("live-secret-key")
	if err == nil {
		fmt.Printf("API Key (live): %s\n", liveTok.String)
	}

	// Create plans in the org's namespace
	nsDs := commerceDatastore.New(ctx)
	nsDs.SetNamespace(org.Namespace())

	plans := []struct {
		slug        string
		name        string
		price       int64
		interval    string
		description string
	}{
		{"bootnode-free", "Bootnode Free", 0, "month", "Free tier: 30M CU/mo, 25 req/s"},
		{"bootnode-payg", "Bootnode Pay-As-You-Go", 0, "month", "PAYG: $0.40/M CU, 300 req/s"},
		{"bootnode-growth", "Bootnode Growth", 4900, "month", "Growth: 100M CU included, $0.35/M overage, 500 req/s"},
		{"bootnode-enterprise", "Bootnode Enterprise", 0, "month", "Enterprise: custom pricing, 1000+ req/s"},
	}

	for _, p := range plans {
		pln := planModel.New(nsDs)
		pln.Slug = p.slug
		pln.GetOrCreate("Slug=", pln.Slug)
		pln.Name = p.name
		pln.Price = currency.Cents(p.price)
		pln.Currency = currency.USD
		pln.Interval = types.Monthly
		pln.IntervalCount = 1
		pln.Description = p.description
		pln.MustPut()
		fmt.Printf("Plan: %s (%s) - $%.2f/mo\n", pln.Name, pln.Slug, float64(pln.Price)/100)
	}

	fmt.Println("\nSeed complete.")
	return nil
}

// Start runs the application
func (app *App) Start() error {
	return app.RootCmd.Execute()
}
