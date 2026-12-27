package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/tellyouwhat/backend/internal/cloudbilling"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/lifecycle"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"github.com/tellyouwhat/backend/internal/adminauth"
	"github.com/tellyouwhat/backend/internal/adminportal"
	"github.com/tellyouwhat/backend/internal/aiconfig"
	"github.com/tellyouwhat/backend/internal/airollout"
	"github.com/tellyouwhat/backend/internal/appstore"
	"github.com/tellyouwhat/backend/internal/appstoreconnect"
	"github.com/tellyouwhat/backend/internal/arkcontrol"
	platformconfig "github.com/tellyouwhat/backend/internal/config"
	"github.com/tellyouwhat/backend/internal/contracts"
	"github.com/tellyouwhat/backend/internal/journal/readaloud"
	"github.com/tellyouwhat/backend/internal/observability"
	"github.com/tellyouwhat/backend/internal/offerdelivery"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/platformops"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/prompteval"
	arkprovider "github.com/tellyouwhat/backend/internal/provider/ark"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("admin stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	configuration, err := loadConfig()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	database, err := mysqlstore.Open(ctx, configuration.databaseDSN)
	if err != nil {
		return fmt.Errorf("connect admin database: %w", err)
	}
	defer database.Close()
	ops := platformops.Store{DB: database}
	defaults, err := platformconfig.LoadOperationsDefaults()
	if err != nil {
		return err
	}
	if err = ops.Initialize(ctx, defaults, time.Now()); err != nil {
		return err
	}
	redisOptions, err := redis.ParseURL(configuration.redisURL)
	if err != nil {
		return fmt.Errorf("parse admin Redis URL: %w", err)
	}
	redisClient := redis.NewClient(redisOptions)
	defer redisClient.Close()
	if err := redisClient.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("connect admin Redis: %w", err)
	}
	repository := adminauth.NewMySQLRepository(database)
	adminAppIDs := make([]string, 0, len(configuration.apps))
	for _, app := range configuration.apps {
		adminAppIDs = append(adminAppIDs, app.id)
	}
	authentication, err := adminauth.NewService(
		repository,
		adminauth.NewRedisStateStore(redisClient),
		adminauth.Config{
			RPID: configuration.rpID, Origin: configuration.origin,
			DisplayName: "Tellyouwhat 管理后台", AppIDs: adminAppIDs,
		},
		time.Now,
	)
	if err != nil {
		return err
	}
	offerClients := make(map[string]adminportal.OfferManager, len(configuration.apps))
	adminApps := make([]adminportal.AdminApp, 0, len(configuration.apps))
	for _, app := range configuration.apps {
		adminApps = append(adminApps, adminportal.AdminApp{ID: app.id, DisplayName: app.displayName})
		if app.signingKey == nil {
			continue
		}
		client, err := appstoreconnect.NewClient(appstoreconnect.Config{
			BaseURL: app.baseURL, IssuerID: app.issuerID, KeyID: app.keyID,
			SubscriptionID: app.subscriptionID, AppAppleID: app.appAppleID, VendorNumber: app.vendorNumber, SigningKey: app.signingKey,
		})
		if err != nil {
			return fmt.Errorf("configure App Store Connect for %s: %w", app.id, err)
		}
		offerClients[app.id] = client
	}
	var bills *cloudbilling.Cache
	var ai *adminportal.AIConfig
	if path := os.Getenv("ARK_MANAGEMENT_CREDENTIAL_FILE"); path != "" {
		billingClient, err := cloudbilling.NewFromFile(path)
		if err != nil {
			return err
		}
		bills = &cloudbilling.Cache{Reader: billingClient}
		bills.Snapshot(time.Now())
		client, err := arkcontrol.NewFromFile(path)
		if err != nil {
			return err
		}
		aliases, err := platformconfig.HealthEndpointAliases()
		if err != nil {
			return err
		}
		endpoints := make(map[contracts.Operation]string)
		for _, op := range contracts.OperationValues() {
			endpoints[op] = os.Getenv("HEALTH_ARK_ENDPOINT_" + strings.ToUpper(string(op)))
		}
		timeout := 90
		if raw := os.Getenv("HEALTH_ARK_TIMEOUT_SECONDS"); raw != "" {
			timeout, err = strconv.Atoi(raw)
			if err != nil || timeout < 1 || timeout > 840 {
				return errors.New("invalid health AI timeout")
			}
		}
		shared := make(map[string]bool)
		for _, key := range []string{"JOURNAL_ARK_LITE_MODEL_ID", "JOURNAL_ARK_PRO_MODEL_ID", "JOURNAL_VOICE_MODEL_ID"} {
			if id := os.Getenv(key); id != "" {
				shared[id] = true
			}
		}
		ai = &adminportal.AIConfig{WritesEnabled: strings.EqualFold(os.Getenv("AI_CONFIG_WRITES_ENABLED"), "true"), SharedEndpoints: shared, TimeoutSeconds: timeout, Store: aiconfig.MySQLStore{DB: database, Aliases: aliases}, Inventory: client, Endpoints: endpoints}
		probe := arkprovider.New(arkprovider.Config{BaseURL: "https://ark.cn-beijing.volces.com", APIKey: os.Getenv("HEALTH_ARK_API_KEY")}, nil, nil)
		ai.Rollouts = &airollout.Service{Aliases: aliases, Configurations: ai.Store, Compatibility: &airollout.Compatibility{Probe: probe}, Store: airollout.Store{DB: database}, Cloud: client, Endpoints: endpoints, Shared: shared, WritesEnabled: strings.EqualFold(os.Getenv("AI_ENDPOINT_WRITES_ENABLED"), "true")}

	}
	background, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()
	control, err := lifecycle.New(os.Getenv("TELLYOUWHAT_DEPLOYMENT_SLOT"))
	if err != nil {
		return err
	}
	background = lifecycle.WithController(background, control)
	prompts := promptconfig.Store{DB: database}
	promptCache, err := promptconfig.Start(background, prompts, configuration.promptDefaults, func(error) { logger.Error("prompt configuration refresh failed; retaining last snapshot") })
	if err != nil {
		return err
	}
	evaluationCipher, err := mysqlstore.NewPayloadCipher(os.Getenv("PAYLOAD_ENCRYPTION_KEY"))
	if err != nil {
		return err
	}
	evaluationCost, err := platformconfig.LoadCostDefaults()
	if err != nil {
		return err
	}
	evaluations := prompteval.Store{DB: database, Cipher: evaluationCipher, Limits: evaluationCost.Limits}
	configuredModels := map[string]costcontrol.TokenPrice{}
	if journal := configuration.promptDefaults["journal"].Journal; journal != nil {
		for _, p := range []promptconfig.Parameters{journal.Organize.Lite, journal.Organize.Pro, journal.Voice.Parameters} {
			configuredModels[p.Model] = evaluationCost.JournalArk
		}
	}
	deliveryStore := &offerdelivery.Store{DB: database, Cipher: evaluationCipher}
	for appID, manager := range offerClients {
		source, ok := manager.(offerdelivery.ReportSource)
		if !ok || !source.ReportsConfigured() {
			continue
		}
		go func(app string, source offerdelivery.ReportSource) {
			ticker := time.NewTicker(6 * time.Hour)
			defer ticker.Stop()
			for {
				if !lifecycle.Wait(background) {
					return
				}
				done, ok := lifecycle.Begin(background)
				if !ok {
					continue
				}
				cycle, cancel := context.WithTimeout(background, 10*time.Minute)
				err := deliveryStore.SyncReports(cycle, app, source, time.Now(), 185)
				cancel()
				done()
				if err != nil && background.Err() == nil {
					logger.Warn("offer redemption report sync incomplete", "app", app)
				}
				select {
				case <-background.Done():
					return
				case <-ticker.C:
				}
			}
		}(appID, source)
	}
	voiceDiscovery, voiceProbe, err := readAloudServices(database, evaluationCost.Limits)
	if err != nil {
		return err
	}
	portal, err := adminportal.NewServer(authentication, offerClients, adminportal.NewMySQLOperationStore(database), adminportal.NewMySQLMetricsReader(database), adminportal.Config{
		Delivery:       deliveryStore,
		VoiceCatalog:   &readaloud.CatalogStore{DB: database},
		VoiceDiscovery: voiceDiscovery, VoiceProbe: voiceProbe,
		VoiceWritesEnabled: strings.EqualFold(os.Getenv("JOURNAL_TTS_WRITES_ENABLED"), "true"),
		AI:                 ai, Evaluations: &evaluations, EvaluationSpeechPrice: evaluationCost.JournalSpeech, EvaluationTextPrice: evaluationCost.JournalArk,
		ConfiguredPromptModels: configuredModels,
		Prompts:                &prompts, PromptCache: promptCache,
		Billing:                 bills,
		Operations:              &ops,
		OperationsWritesEnabled: strings.EqualFold(os.Getenv("PLATFORM_OPERATIONS_WRITES_ENABLED"), "true"),
		PreviewSigningKey:       configuration.previewSigningKey,
		WritesEnabled:           configuration.writesEnabled,
		Apps:                    adminApps,
		Environment:             configuration.environment,
		Readiness: func(ctx context.Context) error {
			if err := database.PingContext(ctx); err != nil {
				return err
			}
			return redisClient.Ping(ctx).Err()
		},
		HTTPMiddleware: observability.Middleware(logger),
	}, time.Now)
	if err != nil {
		return err
	}
	go ops.RunPatrol(background, logger)
	if ai != nil {
		go ai.Rollouts.Run(background)
	}
	closeControl, err := control.Listen("admin")
	if err != nil {
		return err
	}
	defer closeControl()
	server := &http.Server{
		Addr: ":" + configuration.port, Handler: control.Handler(portal.Router()),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second,
	}
	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-shutdown
		stopBackground()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()
	logger.Info("admin service listening", "address", server.Addr)
	err = server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

type config struct {
	port, databaseDSN, redisURL, rpID, origin string
	environment                               string
	apps                                      []adminAppConfig
	previewSigningKey                         []byte
	writesEnabled                             bool
	promptDefaults                            map[string]promptconfig.Policy
}

type adminAppConfig struct {
	id, displayName, baseURL, issuerID, keyID, subscriptionID, appAppleID, vendorNumber string
	signingKey                                                                          *ecdsa.PrivateKey
}

func loadConfig() (config, error) {
	previewSigningKey, err := base64.RawStdEncoding.DecodeString(strings.TrimSpace(os.Getenv("ADMIN_PREVIEW_SIGNING_KEY")))
	if err != nil || len(previewSigningKey) < 32 {
		return config{}, errors.New("ADMIN_PREVIEW_SIGNING_KEY must be at least 32 random bytes encoded as unpadded base64")
	}
	configuration := config{
		port: value("ADMIN_PORT", "8082"), databaseDSN: os.Getenv("DATABASE_DSN"), redisURL: os.Getenv("REDIS_URL"),
		rpID:              value("ADMIN_RP_ID", "admin.tellyouwhat.cn"),
		origin:            value("ADMIN_ORIGIN", "https://admin.tellyouwhat.cn"),
		previewSigningKey: previewSigningKey,
		writesEnabled:     strings.EqualFold(os.Getenv("ADMIN_WRITES_ENABLED"), "true"),
		environment:       value("APP_ENV", "production"),
	}
	if configuration.environment != "production" && configuration.environment != "development" {
		return config{}, errors.New("admin environment must be production or development")
	}
	if _, err := mysql.ParseDSN(configuration.databaseDSN); err != nil || configuration.redisURL == "" {
		return config{}, errors.New("admin database and Redis configuration are required")
	}
	definitions := map[string]struct{ prefix, name string }{
		"health": {"HEALTH", "告你健康"}, "journal": {"JOURNAL", "告你手记"},
	}
	seen := map[string]bool{}
	var promptApps []platformconfig.AppConfig
	for _, id := range strings.Split(value("ADMIN_APPS", "health,journal"), ",") {
		id = strings.TrimSpace(id)
		definition, ok := definitions[id]
		if !ok || seen[id] {
			return config{}, errors.New("ADMIN_APPS must contain unique supported application IDs")
		}
		seen[id] = true
		app, err := loadAdminApp(definition.prefix, id, definition.name)
		if err != nil {
			return config{}, err
		}
		configuration.apps = append(configuration.apps, app)
		promptApps = append(promptApps, platformconfig.AppConfig{Registry: appregistry.App{ID: appregistry.AppID(id)}})
	}
	configuration.promptDefaults, err = platformconfig.LoadPromptDefaults(promptApps...)
	if err != nil {
		return config{}, fmt.Errorf("configure selected admin prompts: %w", err)
	}
	return configuration, nil
}

func loadAdminApp(prefix, id, displayName string) (adminAppConfig, error) {
	read := func(key string) string { return strings.TrimSpace(os.Getenv(prefix + "_" + key)) }
	switch read("APP_STORE_CONNECT_ENABLED") {
	case "false":
		return adminAppConfig{id: id, displayName: displayName}, nil
	case "", "true":
	default:
		return adminAppConfig{}, fmt.Errorf("%s App Store Connect enabled flag must be true or false", id)
	}
	privateKeyPEM, err := os.ReadFile(read("APP_STORE_CONNECT_PRIVATE_KEY_PATH"))
	if err != nil {
		return adminAppConfig{}, fmt.Errorf("read %s App Store Connect private key: %w", id, err)
	}
	privateKey, err := appstore.ParseSigningKeyPEM(privateKeyPEM)
	if err != nil {
		return adminAppConfig{}, fmt.Errorf("%s App Store Connect key is not a valid P-256 private key", id)
	}
	app := adminAppConfig{
		id: id, displayName: displayName,
		baseURL:  value(prefix+"_APP_STORE_CONNECT_BASE_URL", "https://api.appstoreconnect.apple.com"),
		issuerID: read("APP_STORE_CONNECT_ISSUER_ID"), keyID: read("APP_STORE_CONNECT_KEY_ID"),
		subscriptionID: read("APP_STORE_CONNECT_SUBSCRIPTION_ID"), appAppleID: read("APP_STORE_APP_APPLE_ID"), vendorNumber: read("APP_STORE_CONNECT_VENDOR_NUMBER"), signingKey: privateKey,
	}
	if app.issuerID == "" || app.keyID == "" || app.subscriptionID == "" {
		return adminAppConfig{}, fmt.Errorf("%s App Store Connect configuration is required", id)
	}
	return app, nil
}

func value(key string, fallback string) string {
	if result := strings.TrimSpace(os.Getenv(key)); result != "" {
		return result
	}
	return fallback
}
