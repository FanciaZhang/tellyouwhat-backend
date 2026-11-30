package main

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"github.com/tellyouwhat/backend/internal/aiconfig"
	"github.com/tellyouwhat/backend/internal/airollout"
	"github.com/tellyouwhat/backend/internal/platformops"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	redis "github.com/redis/go-redis/v9"

	"github.com/tellyouwhat/backend/internal/albums"
	"github.com/tellyouwhat/backend/internal/appstore"
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/birthday"
	"github.com/tellyouwhat/backend/internal/capability"
	"github.com/tellyouwhat/backend/internal/config"
	"github.com/tellyouwhat/backend/internal/contracts"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/entitlement"
	"github.com/tellyouwhat/backend/internal/gateway"
	"github.com/tellyouwhat/backend/internal/jobs"
	"github.com/tellyouwhat/backend/internal/journal/illustration"
	"github.com/tellyouwhat/backend/internal/journal/illustrationstore"
	journalprovider "github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/journal/readaloud"
	"github.com/tellyouwhat/backend/internal/journal/recordinghttp"
	journalservice "github.com/tellyouwhat/backend/internal/journal/service"
	"github.com/tellyouwhat/backend/internal/journal/simulatortest"
	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/journal/voicestore"
	"github.com/tellyouwhat/backend/internal/lifecycle"
	"github.com/tellyouwhat/backend/internal/media"
	"github.com/tellyouwhat/backend/internal/observability"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/privacy"
	providerapi "github.com/tellyouwhat/backend/internal/provider"
	"github.com/tellyouwhat/backend/internal/provider/ark"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/recognitionquota"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
	"github.com/tellyouwhat/backend/internal/storage/redisstore"
	"github.com/tellyouwhat/backend/internal/usage"
)

type keyRepository interface {
	attestation.KeyStore
	attestation.EnrollmentKeyStore
	entitlement.TransactionBinder
}

type entitlementRepository interface {
	entitlement.Store
	entitlement.NotificationStore
}

type sharedStorage struct {
	prompts   *promptconfig.Cache
	database  *sql.DB
	redis     *redis.Client
	cipher    *mysqlstore.PayloadCipher
	readiness gateway.Readiness
}

type appStorage struct {
	payloadCipher              *mysqlstore.PayloadCipher
	voiceCatalog               *readaloud.CatalogStore
	images                     *illustrationstore.Store
	voiceOrganizations         *voicestore.Store
	background                 *sync.WaitGroup
	prompts                    *promptconfig.Cache
	operations                 platformops.Reader
	executionPolicies          gateway.PolicyResolver
	attemptPrices              providerapi.AtomicReservation
	attemptModels              providerapi.ModelRecorder
	voiceStore                 voice.Store
	nonces                     attestation.NonceStore
	keys                       keyRepository
	entitlements               entitlementRepository
	jobs                       jobs.Store
	outbox                     jobs.OutboxStore
	limiter                    gateway.Quota
	quotaReader                quota.Reader
	freeRecognitionLimiter     gateway.Quota
	freeRecognitionQuotaReader quota.Reader
	recognitionSessions        recognitionquota.Store
	reconciler                 quota.JobAttemptBudget
	capabilityUses             capability.UseStore
	media                      media.Registry
	usage                      usage.Recorder
	privacy                    privacy.Repository
	privacyCache               privacy.CacheCleaner
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	platform, err := config.LoadPlatform()
	if err != nil {
		return err
	}
	birthdayOnly := len(platform.Apps) == 1 && platform.Apps[0].Registry.ID == appregistry.Birthday
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	control, err := lifecycle.New(os.Getenv("TELLYOUWHAT_DEPLOYMENT_SLOT"))
	if err != nil {
		return err
	}
	ctx = lifecycle.WithController(ctx, control)

	rootPEM, err := os.ReadFile(platform.AppAttestRootPEMPath)
	if err != nil {
		return err
	}
	attestationRoots := x509.NewCertPool()
	if !attestationRoots.AppendCertsFromPEM(rootPEM) {
		return errors.New("APP_ATTEST_ROOT_PEM_PATH contains no certificates")
	}
	var tosStore *media.TOSStore
	if !birthdayOnly {
		tosStore, err = media.NewTOSStore(platform.TOS)
		if err != nil {
			return err
		}
	}
	shared, closeStorage, err := openSharedStorage(ctx, platform)
	if err != nil {
		return err
	}
	defer closeStorage()
	var background sync.WaitGroup
	defer func() { stop(); background.Wait() }()
	if platform.StorageMode == "mysql" && !birthdayOnly {
		defaults, err := config.LoadOperationsDefaults()
		if err != nil {
			return err
		}
		if err = (platformops.Store{DB: shared.database}).Initialize(ctx, defaults, time.Now()); err != nil {
			return err
		}
		promptDefaults, err := config.LoadPromptDefaults(platform.Apps...)
		if err != nil {
			return err
		}
		shared.prompts, err = promptconfig.Start(ctx, promptconfig.Store{DB: shared.database}, promptDefaults, func(error) { logger.Error("prompt configuration refresh failed; retaining last snapshot") })
		if err != nil {
			return err
		}
	}
	costController, err := newAICostController(platform, shared)
	if err != nil {
		return err
	}

	registryEntries := make([]appregistry.App, 0, len(platform.Apps))
	routers := make(map[appregistry.AppID]http.Handler, len(platform.Apps))
	var albumGateway *albums.Gateway
	for _, appConfig := range platform.Apps {
		registryEntries = append(registryEntries, appConfig.Registry)
		if appConfig.Registry.ID == appregistry.Albums {
			albumConfig, configErr := albums.LoadGatewayConfig(os.Getenv)
			if configErr != nil {
				return fmt.Errorf("album API configuration: %w", configErr)
			}
			if err := validateAlbumGatewayIdentity(platform, appConfig.Registry, albumConfig); err != nil {
				return err
			}
			startup, cancel := context.WithTimeout(ctx, 30*time.Second)
			var albumRegistryRows int
			if queryErr := shared.database.QueryRowContext(startup, `SELECT COUNT(*) FROM apps WHERE app_id='albums'`).Scan(&albumRegistryRows); queryErr != nil || albumRegistryRows != 1 {
				cancel()
				return errors.New("album App Attest requires the shared platform registry migration")
			}
			albumGateway, err = albums.NewGateway(startup, albumConfig, nil)
			cancel()
			if err != nil {
				return fmt.Errorf("build app albums: %w", err)
			}
			defer albumGateway.Close()
			nonces := redisstore.NewNonceStore(shared.redis, "albums")
			keys := mysqlstore.NewKeyRepository(shared.database, "albums")
			routers[appregistry.Albums] = newAlbumAttestedHandler(appConfig, nonces, keys, attestationRoots,
				shared.readiness, albumGateway, albumGateway.GuardAttestationBootstrap)
			continue
		}
		storage := storageForApp(platform, shared, appConfig)
		storage.prompts = shared.prompts
		storage.background = &background
		appReadiness := shared.readiness
		if platform.StorageMode == "mysql" && appConfig.Registry.ID == appregistry.Health {
			appReadiness, err = readinessWithWorker(shared.readiness, platform.WorkerAsyncURL, nil)
			if err != nil {
				return err
			}
		}
		router, buildErr := buildAppHandler(ctx, platform, appConfig, storage, costController, appReadiness, attestationRoots, tosStore, logger)
		if buildErr != nil {
			return fmt.Errorf("build app %s: %w", appConfig.Registry.ID, buildErr)
		}
		routers[appConfig.Registry.ID] = router
	}
	registry, err := appregistry.New(registryEntries)
	if err != nil {
		return err
	}
	hostMux, err := appregistry.NewHostMux(registry, routers)
	if err != nil {
		return err
	}

	closeControl, err := control.Listen("gateway")
	if err != nil {
		return err
	}
	defer closeControl()
	server := &http.Server{
		Addr:              ":" + platform.Port,
		Handler:           control.Handler(hostMux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	errChannel := make(chan error, 1)
	go func() {
		logger.Info("gateway listening", "port", platform.Port, "environment", platform.Environment, "apps", len(platform.Apps))
		errChannel <- server.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		if albumGateway != nil {
			albumGateway.BeginDrain()
		}
		shutdownContext, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return server.Shutdown(shutdownContext)
	case err := <-errChannel:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func newAICostController(platform config.PlatformConfig, shared sharedStorage) (*costcontrol.Controller, error) {
	if !platform.AICost.Valid() {
		return nil, nil
	}
	var store costcontrol.Store = costcontrol.NewMemoryStore()
	if platform.StorageMode == "mysql" {
		store = mysqlstore.NewCostControlStore(shared.database)
	}
	return costcontrol.New(store, platform.AICost.Limits, time.Now)
}

func readinessWithWorker(base gateway.Readiness, asyncURL string, client *http.Client) (gateway.Readiness, error) {
	workerURL, err := url.Parse(asyncURL)
	if err != nil || (workerURL.Scheme != "http" && workerURL.Scheme != "https") || workerURL.Host == "" {
		return nil, errors.New("WORKER_ASYNC_URL must be an absolute HTTP URL")
	}
	workerURL.Path = "/healthz"
	workerURL.RawPath = ""
	workerURL.RawQuery = ""
	workerURL.Fragment = ""
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	return gateway.ReadinessFunc(func(ctx context.Context) error {
		if base == nil {
			return errors.New("shared storage readiness is unavailable")
		}
		if err := base.Ready(ctx); err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, workerURL.String(), nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err != nil {
			return fmt.Errorf("worker readiness: %w", err)
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 8<<10))
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return fmt.Errorf("worker readiness status %d", response.StatusCode)
		}
		return nil
	}), nil
}

func openSharedStorage(ctx context.Context, platform config.PlatformConfig) (sharedStorage, func(), error) {
	if platform.StorageMode == "memory" {
		return sharedStorage{readiness: gateway.ReadinessFunc(func(context.Context) error { return nil })}, func() {}, nil
	}
	database, err := mysqlstore.Open(ctx, platform.DatabaseDSN)
	if err != nil {
		return sharedStorage{}, nil, err
	}
	redisClient, err := redisstore.Open(ctx, platform.RedisURL)
	if err != nil {
		_ = database.Close()
		return sharedStorage{}, nil, err
	}
	cipher, err := mysqlstore.NewPayloadCipher(platform.PayloadEncryptionKey)
	if err != nil {
		_ = database.Close()
		_ = redisClient.Close()
		return sharedStorage{}, nil, err
	}
	readiness := gateway.ReadinessFunc(func(readyContext context.Context) error {
		if err := database.PingContext(readyContext); err != nil {
			return err
		}
		return redisClient.Ping(readyContext).Err()
	})
	return sharedStorage{database: database, redis: redisClient, cipher: cipher, readiness: readiness}, func() {
		_ = database.Close()
		_ = redisClient.Close()
	}, nil
}

func storageForApp(platform config.PlatformConfig, shared sharedStorage, appConfig config.AppConfig) appStorage {
	appID := string(appConfig.Registry.ID)
	limits := appConfig.Quota
	if platform.StorageMode == "memory" {
		limiter := quota.NewMemoryLimiter(limits)
		storage := appStorage{
			nonces: attestation.NewMemoryNonceStore(), keys: attestation.NewMemoryKeyStore(),
			entitlements: entitlement.NewMemoryStore(), jobs: jobs.NewMemoryStore(),
			limiter: limiter, quotaReader: limiter, reconciler: limiter,
			capabilityUses: capability.NewMemoryUseStore(), media: media.NewMemoryRegistry(),
			usage: usage.NewMemoryRecorder(), privacy: privacy.NewMemoryRepository(), voiceStore: voice.NewMemoryStore(),
		}
		if appConfig.Registry.ID == appregistry.Health {
			freeLimiter := quota.NewMemoryLimiter(appConfig.FreeRecognitionQuota)
			storage.freeRecognitionLimiter = freeLimiter
			storage.freeRecognitionQuotaReader = freeLimiter
			storage.recognitionSessions = recognitionquota.NewMemoryStore()
			storage.reconciler = quota.NewRoutedTokenReconciler(limiter, freeLimiter)
		}
		return storage
	}
	ops := platformops.Store{DB: shared.database}
	limiter := redisstore.NewQuotaLimiter(shared.redis, limits, appID)
	if appConfig.Registry.ID != appregistry.Birthday {
		limiter.ResolveLimits = platformops.QuotaResolver(ops, appID, limits, false)
	}
	jobRepository := mysqlstore.NewJobRepository(shared.database, shared.cipher, appID)
	storage := appStorage{
		payloadCipher:      shared.cipher,
		images:             &illustrationstore.Store{Database: shared.database, Cipher: shared.cipher},
		voiceOrganizations: &voicestore.Store{Database: shared.database, Cipher: shared.cipher},
		voiceCatalog:       &readaloud.CatalogStore{DB: shared.database},
		operations:         ops,
		executionPolicies:  aiconfig.Resolver{Store: aiconfig.MySQLStore{DB: shared.database}},
		attemptPrices:      (airollout.Store{DB: shared.database}).Reservation(arkEndpoints(appConfig.Ark)),
		attemptModels:      (airollout.Store{DB: shared.database}).RecordModel(arkEndpoints(appConfig.Ark)),
		nonces:             redisstore.NewNonceStore(shared.redis, appID), keys: mysqlstore.NewKeyRepository(shared.database, appID),
		entitlements: mysqlstore.NewEntitlementRepository(shared.database, appID), jobs: jobRepository,
		outbox: jobRepository, limiter: limiter, quotaReader: limiter, reconciler: limiter,
		capabilityUses: redisstore.NewCapabilityUseStore(shared.redis, appID),
		media:          mysqlstore.NewMediaRepository(shared.database, appID), usage: mysqlstore.NewUsageRepository(shared.database, appID),
		privacy: mysqlstore.NewPrivacyRepository(shared.database, appID), privacyCache: redisstore.NewPrivacyCleaner(shared.redis, appID),
	}
	if appConfig.Registry.ID == appregistry.Journal {
		storage.privacy = mysqlstore.NewJournalPrivacyRepository(shared.database, storage.images.Withdraw)
	}
	if appConfig.Registry.ID == appregistry.Health {
		freeLimiter := redisstore.NewQuotaLimiter(shared.redis, appConfig.FreeRecognitionQuota, appID)
		freeLimiter.ResolveLimits = platformops.QuotaResolver(ops, appID, appConfig.FreeRecognitionQuota, true)
		storage.freeRecognitionLimiter = freeLimiter
		storage.freeRecognitionQuotaReader = freeLimiter
		recognition := redisstore.NewRecognitionQuotaStore(shared.redis, appID)
		recognition.ResolveDailyLimit = func(ctx context.Context) (int, error) {
			r, err := ops.Current(ctx)
			if err != nil {
				return 0, err
			}
			return r.Policy.Apps[appID].FreeDailySessions, nil
		}
		storage.recognitionSessions = recognition
		storage.reconciler = quota.NewRoutedTokenReconciler(limiter, freeLimiter)
	}
	if shared.redis != nil {
		storage.voiceStore = voice.RedisStore{Client: shared.redis, Cipher: shared.cipher}
	} else {
		storage.voiceStore = voice.NewMemoryStore()
	}
	return storage
}

func buildAppHandler(
	ctx context.Context,
	platform config.PlatformConfig,
	appConfig config.AppConfig,
	storage appStorage,
	costController *costcontrol.Controller,
	readiness gateway.Readiness,
	attestationRoots *x509.CertPool,
	tosStore *media.TOSStore,
	logger *slog.Logger,
) (*gin.Engine, error) {
	app := appConfig.Registry
	attestationVerifier := attestation.NewAppleAttestationVerifier(app.TeamID, app.BundleID, appConfig.AttestationEnvironment, attestationRoots)
	enrollment := attestation.NewEnrollmentService(attestation.EnrollmentConfig{
		AppID: string(app.ID), Environment: appConfig.AttestationEnvironment,
		AllowedBuilds: appConfig.AllowedBuilds,
	}, storage.nonces, storage.keys, attestationVerifier, time.Now)
	authenticator := attestation.NewService(
		storage.nonces, storage.keys, attestation.NewAppleAssertionVerifier(app.TeamID, app.BundleID), time.Now,
	).RequireEnvironment(appConfig.AttestationEnvironment)
	var entitlementChecker gateway.EntitlementChecker = entitlement.NewChecker(storage.entitlements, time.Now)
	var voiceEntitlements entitlement.Reader = storage.entitlements
	activator, productionSync, notifications, err := commerceServices(platform.Environment, appConfig, storage.keys, storage.entitlements)
	if err != nil {
		return nil, err
	}
	var recordingPrivacy *journalRecordingPrivacy
	if appConfig.JournalRecording != nil {
		if app.ID != appregistry.Journal || storage.background == nil {
			return nil, errors.New("Journal recording storage requires managed lifecycle")
		}
		store, err := voice.NewEnvironmentRecordingJobStore(appConfig.JournalRecording.Root, platform.Environment, time.Now)
		if err != nil {
			return nil, errors.New("Journal recording storage is unavailable or belongs to another environment")
		}
		if storage.payloadCipher == nil {
			return nil, errors.New("Journal recording storage requires payload encryption")
		}
		store.UseCipher(storage.payloadCipher)
		recordingPrivacy = &journalRecordingPrivacy{store: store, next: storage.privacyCache}
		storage.privacyCache = recordingPrivacy
		runRecordingRetention(ctx, store, storage.background, logger)
	}
	var speechConfig *readAloudConfig
	if app.ID == appregistry.Journal && storage.voiceOrganizations != nil {
		storage.privacyCache = &journalVoiceOrganizationPrivacy{store: storage.voiceOrganizations, next: storage.privacyCache}
	}
	var speechPrivacy *readAloudPrivacy
	if app.ID == appregistry.Journal {
		var err error
		speechConfig, err = loadReadAloudConfig()
		if err != nil {
			return nil, err
		}
		if speechConfig != nil {
			speechPrivacy = &readAloudPrivacy{next: storage.privacyCache}
			storage.privacyCache = speechPrivacy
		}
	}
	var simulator *simulatortest.Service
	if path := appConfig.ReadAloudSimulatorCredentialsFile; path != "" {
		if speechConfig == nil || storage.voiceCatalog == nil {
			return nil, errors.New("simulator read-aloud integration requires enabled TTS and durable storage")
		}
		simulator, err = simulatortest.New(path, platform.Environment, app, storage.nonces, time.Now)
		if err != nil {
			return nil, err
		}
		repository := simulatortest.PrivacyRepository{Repository: storage.privacy, DB: storage.voiceCatalog.DB, Simulator: simulator}
		if err := repository.Ready(ctx); err != nil {
			return nil, err
		}
		storage.privacy = repository
		storage.media = simulatortest.MediaRegistry{Registry: storage.media, Simulator: simulator, Uses: storage.capabilityUses}
	}
	if simulator != nil {
		access := &entitlement.DevelopmentAccess{AppID: string(app.ID), Purchases: storage.entitlements,
			Keys: simulatortest.GrantKeys{KeyStore: storage.keys, Simulator: simulator}, Grants: simulator.DevelopmentGrants, Now: time.Now}
		entitlementChecker, voiceEntitlements, activator = access, access, access
	}
	privacyService := privacy.NewService(storage.privacy, tosStore, storage.privacyCache, time.Now)
	mediaService := media.NewService(tosStore, storage.media, time.Now)

	dependencies := gateway.Dependencies{
		Operations: storage.operations,
		App:        app, Authenticator: authenticator, Entitlements: entitlementChecker,
		Quota: storage.limiter, QuotaReader: storage.quotaReader,
		Enrollment: enrollment, Activator: activator, ProductionEntitlement: productionSync,
		AppStoreNotifications: notifications, Usage: storage.usage, Readiness: readiness,
		PromptConfig: storage.prompts,
		Privacy:      privacyService, Consent: privacyService, Media: mediaService,
		ManagedProduct: gateway.ManagedProduct{
			ProductID: app.ManagedAIProductID, BillingPeriod: appConfig.Product.BillingPeriod,
			DailyTokenLimit: appConfig.Quota.DailyTokensPerTransaction, MonthlyTokenLimit: appConfig.Quota.MonthlyTokensPerTransaction,
			Provider: "Volcengine Ark", ModelDisclosure: "The server selects a model for each fixed application operation.",
			MediaRetention: "up to 24 hours", JobRetention: "up to 24 hours",
			PrivacyURL: appConfig.Product.PrivacyURL, TermsURL: appConfig.Product.TermsURL,
			PrivacyChoicesURL: appConfig.Product.PrivacyChoicesURL, SupportURL: appConfig.Product.SupportURL,
		},
		HTTPMiddleware: observability.MiddlewareForApp(logger, string(app.ID)),
	}
	if recordingPrivacy != nil {
		dependencies.JournalRecordingStorage = recordingPrivacy.store
	}
	if simulator != nil {
		dependencies.ReadAloudSimulatorAuthenticator = simulator
	}
	if platform.TrustedIPHeader != "" {
		dependencies.IPResolver = func(request *http.Request) string {
			if value := request.Header.Get(platform.TrustedIPHeader); value != "" {
				return value
			}
			return request.RemoteAddr
		}
	}

	switch app.ID {
	case appregistry.Birthday:
		if costController == nil {
			return nil, errors.New("birthday requires project cost controls")
		}
		dependencies.AllowedConsentScopes = []string{privacy.ManagedAIScope}
		dependencies.BirthdayAssistant = birthday.New(birthday.Config{BaseURL: appConfig.JournalAI.BaseURL, APIKey: appConfig.JournalAI.APIKey, Model: appConfig.JournalAI.LiteModel}, &http.Client{Timeout: time.Duration(appConfig.JournalAI.TimeoutSeconds) * time.Second}, costController, appConfig.BirthdayPrice)
	case appregistry.Health:
		dependencies.ExecutionPolicies = storage.executionPolicies
		configureHealthConsents(&dependencies)
		manifest, err := contracts.LoadManifest(appConfig.SchemaManifestPath)
		if err != nil {
			return nil, err
		}
		var modelProvider providerapi.Client = ark.New(appConfig.Ark, http.DefaultClient, tosStore)
		if costController != nil {
			budgeted := providerapi.NewBudgetedClient(modelProvider, costController, string(app.ID), platform.AICost.HealthArk)
			budgeted.ReserveAttempt = storage.attemptPrices
			budgeted.RecordModel = storage.attemptModels
			modelProvider = budgeted
		}
		jobService := jobs.NewService(storage.jobs, time.Now)
		capabilities := capability.NewService([]byte(platform.JobCapabilitySecret), storage.capabilityUses, time.Now)
		var dispatcher jobs.Dispatcher
		if platform.StorageMode == "memory" {
			dispatcher = jobs.NewLocalDispatcher(jobs.NewWorker(storage.jobs, modelProvider, storage.reconciler))
		} else {
			workerInvoker := jobs.NewHTTPDispatcher(platform.WorkerAsyncURL, platform.WorkerSecret, string(app.ID), nil)
			pump := jobs.NewOutboxPump(storage.outbox, workerInvoker, time.Now)
			go func() {
				if err := pump.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
					logger.Error("job outbox pump stopped", "app_id", app.ID, "error", err)
				}
			}()
			dispatcher = jobs.DurableQueueDispatcher{}
		}
		dependencies.Provider = modelProvider
		dependencies.FreeRecognitionQuota = storage.freeRecognitionLimiter
		dependencies.FreeRecognitionQuotaReader = storage.freeRecognitionQuotaReader
		dependencies.RecognitionSessions = storage.recognitionSessions
		dependencies.Jobs = jobService
		dependencies.Dispatcher = dispatcher
		dependencies.Capabilities = capabilities
		dependencies.Contracts = manifest
	case appregistry.Journal:
		dependencies.AllowedConsentScopes = []string{privacy.ManagedAIScope, privacy.JournalIllustrationScope, privacy.JournalReadAloudScope}
		dependencies.ReadAloudCatalog = storage.voiceCatalog
		if speechConfig != nil {
			speech, access, err := configuredReadAloud(ctx, speechConfig, storage, costController, privacyService, simulator, voiceEntitlements, simulator != nil)
			if err != nil {
				return nil, err
			}
			dependencies.ReadAloudSessions = speech
			dependencies.ReadAloudAccess = access
			speechPrivacy.sessions = speech
			storage.background.Add(1)
			go func() { defer storage.background.Done(); speech.Run() }()
		}
		if appConfig.JournalImage != nil {
			if storage.images == nil || storage.background == nil || costController == nil {
				return nil, errors.New("Journal images require durable storage and managed background tasks")
			}
			if err := storage.images.Ready(ctx); err != nil {
				return nil, errors.New("Journal image schema unavailable")
			}
			image := appConfig.JournalImage
			provider, err := illustration.NewProvider(image.BaseURL, image.APIKey, image.Model, nil)
			if err != nil {
				return nil, err
			}
			imageService := &illustration.Service{Store: storage.images, Generator: &illustration.BudgetedGenerator{Next: provider, Controller: costController, MaxCostNanos: image.MaxCostNanos, SettlementFailed: func() { logger.Error("Journal image cost settlement failed") }}, Prompts: storage.prompts, Now: time.Now}
			imageService.Authorize = func(ctx context.Context, owner string) bool {
				principal := attestation.Principal{AppID: "journal", KeyID: owner}
				allowed, err := entitlementChecker.HasManagedSubscription(ctx, principal)
				if err != nil || !allowed {
					return false
				}
				allowed, err = privacyService.HasRequiredConsents(ctx, principal, []string{privacy.ManagedAIScope, privacy.JournalIllustrationScope})
				return err == nil && allowed && platformops.Check(ctx, storage.operations, "journal", "journal.illustration") == nil
			}
			dependencies.JournalIllustrations = imageService
			storage.background.Add(1)
			go func() { defer storage.background.Done(); imageService.Run(ctx) }()
		}
		var model journalprovider.Organizer = journalprovider.New(journalprovider.Config{
			BaseURL: appConfig.JournalAI.BaseURL, APIKey: appConfig.JournalAI.APIKey,
			LiteModel: appConfig.JournalAI.LiteModel, ProModel: appConfig.JournalAI.ProModel,
		}, &http.Client{})
		if costController != nil {
			model = journalprovider.NewBudgetedClient(model, costController, string(app.ID), platform.AICost.JournalArk)
		}
		organizer := &journalservice.Organizer{
			Model: model, Config: storage.prompts, LiteMaxCharacters: 6_000, LiteMaxBooks: 24, LiteMaxTags: 80,
			AnalysisVersion: journalprovider.OrganizationAnalysisVersion,
		}
		var organization *voice.OrganizationService
		if storage.voiceOrganizations != nil {
			if storage.background == nil || costController == nil || storage.prompts == nil {
				return nil, errors.New("Journal AI jobs require managed durable storage, policy and budget")
			}
			if err := storage.voiceOrganizations.Ready(ctx); err != nil {
				return nil, errors.New("Journal AI jobs schema unavailable")
			}
			organization = &voice.OrganizationService{Store: storage.voiceOrganizations, Prompts: storage.prompts, Now: time.Now}
			dependencies.JournalVoiceOrganizations = organization
		}
		if appConfig.VoiceEnabled {
			if (appConfig.VoiceASR.APIKey == "" && (appConfig.VoiceASR.AppKey == "" || appConfig.VoiceASR.AccessKey == "")) || appConfig.VoiceModel == "" || len(platform.JobCapabilitySecret) < 32 {
				return nil, errors.New("voice requires speech credentials, model, and a 32-byte capability secret")
			}
			voiceLogger := logger.With("app_id", app.ID, "component", "journal_voice")
			var speech voice.Speech = voice.ASR{Config: appConfig.VoiceASR, Prompts: storage.prompts}
			var rewriter voice.Rewriter = voice.ArkRewriter{BaseURL: appConfig.JournalAI.BaseURL, APIKey: appConfig.JournalAI.APIKey, Model: appConfig.VoiceModel, Logger: voiceLogger}
			if costController != nil {
				speech = voice.NewBudgetedSpeech(speech, costController, string(app.ID), platform.AICost.JournalSpeech)
				rewriter = voice.NewBudgetedRewriter(rewriter, costController, string(app.ID), platform.AICost.JournalArk)
			}
			if storage.prompts != nil {
				rewriter = voice.ConfiguredRewriter{Next: rewriter, Config: storage.prompts}
			}
			admitRewrite := func(ctx context.Context, p attestation.Principal, ip string, snapshot voice.Snapshot, reserveSecondPass bool) (func(voice.RewriteResult, error), error) {
				fast, err := voice.PrepareRewrite(ctx, snapshot, 0, appConfig.VoiceModel)
				if err != nil {
					return nil, err
				}
				estimated := len(fast.Body) + fast.Parameters.MaxOutputTokens
				if reserveSecondPass {
					snapshot.Organization = false
					full, err := voice.PrepareRewrite(ctx, snapshot, 0, appConfig.VoiceModel)
					if err != nil {
						return nil, err
					}
					estimated += len(full.Body) + full.Parameters.MaxOutputTokens
				}
				account := p.TransactionID
				if account == "" {
					account = p.KeyID
				}
				lease, err := storage.limiter.Acquire(ctx, quota.Identity{DeviceID: p.DeviceID, TransactionID: account, IP: ip}, contracts.Operation("journal.voice"), estimated, "", time.Now())
				if err != nil {
					return nil, err
				}
				return func(result voice.RewriteResult, callErr error) {
					actual := result.InputTokens + result.OutputTokens
					if callErr != nil && actual == 0 {
						actual = estimated
					}
					lease.Release(actual)
				}, nil
			}
			if organization != nil {
				organization.Model = rewriter
				organization.Authorize = func(ctx context.Context, owner string) bool {
					principal := attestation.Principal{AppID: "journal", KeyID: owner}
					allowed, err := entitlementChecker.HasManagedSubscription(ctx, principal)
					if err != nil || !allowed {
						return false
					}
					allowed, err = privacyService.HasRequiredConsents(ctx, principal, []string{privacy.ManagedAIScope})
					return err == nil && allowed && platformops.Check(ctx, storage.operations, "journal", "journal.voice.rewrite") == nil
				}
				organization.Admit = func(ctx context.Context, job voice.OrganizationJob, snapshot voice.Snapshot) (func(voice.RewriteResult, error), error) {
					return admitRewrite(ctx, job.Principal, job.IP, snapshot, job.Plan.Version == voice.OrganizationVersion)
				}
				organization.Usage = func(ctx context.Context, owner, id string, result voice.RewriteResult) {
					if simulatortest.IsKey(owner) {
						return
					}
					if err := storage.usage.Record(ctx, usage.Record{RequestID: id, KeyID: owner, Operation: contracts.Operation("journal.voice"), InputTokens: result.InputTokens, OutputTokens: result.OutputTokens, OccurredAt: time.Now()}); err != nil {
						voiceLogger.Error("voice organization usage record failed")
					}
				}
			}
			var recordingExecutor *voice.RecordingExecutor
			if appConfig.JournalRecording != nil && appConfig.JournalRecording.Enabled {
				if recordingPrivacy == nil || costController == nil {
					return nil, errors.New("Journal recording dependencies unavailable")
				}
				asr := appConfig.VoiceASR
				asr.URL, asr.ResourceID = "https://openspeech.bytedance.com/api/v3/auc/bigmodel", "volc.seedasr.auc"
				recordingExecutor = &voice.RecordingExecutor{Store: recordingPrivacy.store, Provider: voice.RecordingASR{Config: asr}, Rewriter: rewriter, Budget: costController, AppID: "journal", Price: platform.AICost.JournalSpeech}
				recordingPrivacy.handler = recordinghttp.New(recordingExecutor, rewriter, time.Now)
				recordingPrivacy.handler.UseUploadSecret([]byte(platform.JobCapabilitySecret))
				dependencies.JournalRecordings = recordingPrivacy.handler
			}
			dependencies.Voice = &voice.Service{Store: storage.voiceStore, Speech: speech, Model: rewriter, Secret: []byte(platform.JobCapabilitySecret), Logger: voiceLogger, Usage: func(ctx context.Context, identity voice.Identity, input, output int) {
				// Explicit simulator calls use the real cost ledger without inventing an Apple key row.
				if simulatortest.IsKey(identity.KeyID) {
					return
				}
				if err := storage.usage.Record(ctx, usage.Record{RequestID: uuid.NewString(), KeyID: identity.KeyID, Operation: contracts.Operation("journal.voice"), InputTokens: input, OutputTokens: output, OccurredAt: time.Now()}); err != nil {
					logger.Error("voice usage record failed")
				}
			}}
			if storage.operations != nil {
				dependencies.Voice.ResolveLimit = func(ctx context.Context) (int, error) {
					r, err := storage.operations.Current(ctx)
					if err != nil {
						return 0, err
					}
					if err = r.Policy.Check("journal", "journal.voice"); err != nil {
						return 0, err
					}
					return r.Policy.Apps["journal"].VoicePeriodMinutes * 60000, nil
				}
			}
			dependencies.VoiceEntitlements = voiceEntitlements
			if recordingExecutor != nil {
				recordingExecutor.Prompts = storage.prompts
				recordingExecutor.AdmitDraft = func(ctx context.Context, p attestation.Principal, ip string, snapshot voice.Snapshot) (func(voice.RewriteResult, error), error) {
					return admitRewrite(ctx, p, ip, snapshot, false)
				}
				recordingExecutor.DraftUsage = func(ctx context.Context, p attestation.Principal, id string, result voice.RewriteResult) {
					if err := storage.usage.Record(ctx, usage.Record{RequestID: id, KeyID: p.KeyID, DeviceID: p.DeviceID, TransactionID: p.TransactionID,
						Operation: contracts.Operation("journal.voice"), InputTokens: result.InputTokens, OutputTokens: result.OutputTokens, OccurredAt: time.Now()}); err != nil {
						voiceLogger.Error("Journal recording draft usage unavailable")
					}
				}
				recordingExecutor.Authorize = func(ctx context.Context, owner string) (bool, error) {
					principal := attestation.Principal{AppID: "journal", KeyID: owner}
					allowed, err := entitlementChecker.HasManagedSubscription(ctx, principal)
					if err != nil || !allowed {
						return allowed, err
					}
					allowed, err = privacyService.HasRequiredConsents(ctx, principal, []string{privacy.ManagedAIScope})
					if err != nil || !allowed {
						return allowed, err
					}
					return true, platformops.Check(ctx, storage.operations, "journal", "journal.voice.recording")
				}
				recordingExecutor.Admit = func(ctx context.Context, owner string, job voice.RecordingJob) error {
					record, ok, err := voiceEntitlements.Get(ctx, owner)
					if err != nil {
						return err
					}
					if !ok || !record.ExpiresAt.After(time.Now()) || record.StartedAt.IsZero() {
						return voice.ErrInvalid
					}
					account := record.TransactionID
					if account == "" && record.Environment == "development" {
						account = owner
					}
					if account == "" {
						return voice.ErrInvalid
					}
					identity := voice.Identity{Owner: record.Environment + ":" + account, KeyID: owner, Anchor: record.StartedAt, ExpiresAt: record.ExpiresAt}
					return dependencies.Voice.AdmitRecording(ctx, identity, job)
				}
				storage.background.Add(1)
				go func() { defer storage.background.Done(); recordingExecutor.Run(ctx, voiceLogger) }()
			}
		}
		dependencies.JournalOrganizer = organizer
		dependencies.JournalAnalysisVersion = organizer.AnalysisVersion
		dependencies.RequiredConsentScopes = []string{privacy.ManagedAIScope}
	default:
		return nil, errors.New("unsupported app runtime")
	}
	if repository, ok := storage.privacy.(*mysqlstore.PrivacyRepository); ok {
		base := dependencies.Readiness
		dependencies.Readiness = gateway.ReadinessFunc(func(ctx context.Context) error {
			if err := base.Ready(ctx); err != nil {
				return err
			}
			return repository.CheckConsentScopes(ctx, dependencies.AllowedConsentScopes)
		})
	}
	server := gateway.New(dependencies)
	if organization := dependencies.JournalVoiceOrganizations; organization != nil {
		storage.background.Add(1)
		go func() { defer storage.background.Done(); organization.Run(ctx) }()
	}
	return server.Router(), nil
}

func configureHealthConsents(dependencies *gateway.Dependencies) {
	dependencies.AllowedConsentScopes = []string{
		privacy.AdultScope, privacy.Age14PlusScope, privacy.GuardianConsentScope, privacy.PrivacyTermsScope, privacy.LifetimeBYOKScope,
		privacy.ManagedAIScope, privacy.FreeRecognitionScope, privacy.SensitiveHealthScope,
	}
	dependencies.RequiredConsentScopes = []string{privacy.HealthEligibilityScope, privacy.SensitiveHealthScope}
}

func commerceServices(
	environment string,
	appConfig config.AppConfig,
	keys keyRepository,
	store entitlementRepository,
) (gateway.EntitlementActivator, gateway.ProductionEntitlementSync, gateway.AppStoreNotificationProcessor, error) {
	if appConfig.Registry.ID == appregistry.Birthday {
		return nil, nil, nil, nil
	}
	if environment == "development" && appConfig.AppStore.Environment != "Sandbox" {
		return nil, nil, nil, errors.New("development purchases require Apple Sandbox")
	}
	rootPEM, err := os.ReadFile(appConfig.AppStore.RootPEMPath)
	if err != nil {
		return nil, nil, nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(rootPEM) {
		return nil, nil, nil, errors.New("App Store root PEM contains no certificates")
	}
	privateKeyPEM, err := os.ReadFile(appConfig.AppStore.PrivateKeyPath)
	if err != nil {
		return nil, nil, nil, err
	}
	signingKey, err := appstore.ParseSigningKeyPEM(privateKeyPEM)
	if err != nil {
		return nil, nil, nil, err
	}
	environments := []string{appConfig.AppStore.Environment}
	if appConfig.AppStore.Environment == "Both" {
		environments = []string{"Production", "Sandbox"}
	}
	resolvers := make([]appstore.SubscriptionResolving, 0, len(environments))
	processors := make([]appstore.NotificationProcessing, 0, len(environments))
	for _, appStoreEnvironment := range environments {
		baseURL := "https://api.storekit.apple.com"
		if appStoreEnvironment == "Sandbox" {
			baseURL = "https://api.storekit-sandbox.apple.com"
		}
		verifier := appstore.NewTransactionVerifier(appstore.VerifierConfig{
			Roots: roots, BundleID: appConfig.Registry.BundleID, AppAppleID: appConfig.Registry.AppAppleID,
			Environment: appStoreEnvironment, ProductIDs: appConfig.ManagedAIProductIDs, Now: time.Now,
		})
		api := appstore.NewAPIClient(appstore.APIClientConfig{
			BaseURL: baseURL, KeyID: appConfig.AppStore.KeyID, IssuerID: appConfig.AppStore.IssuerID,
			BundleID: appConfig.Registry.BundleID, AppAppleID: appConfig.Registry.AppAppleID,
			Environment: appStoreEnvironment, SigningKey: signingKey,
			HTTPClient: &http.Client{Timeout: 30 * time.Second}, Now: time.Now,
		})
		resolver := appstore.NewSubscriptionResolver(verifier, api, time.Now)
		resolvers = append(resolvers, resolver)
		processors = append(processors, appstore.NewNotificationProcessor(verifier, resolver))
	}
	resolver := appstore.NewMultiEnvironmentSubscriptionResolver(resolvers...)
	production := entitlement.NewProductionService(store, entitlement.NewAppStoreSubscriptionResolver(resolver), time.Now).WithTransactionBinder(keys)
	notifications := entitlement.NewNotificationService(
		store, entitlement.NewAppStoreNotificationResolver(appstore.NewMultiEnvironmentNotificationProcessor(processors...)),
	)
	return nil, production, notifications, nil
}

func arkEndpoints(c ark.Config) map[contracts.Operation]string {
	out := map[contracts.Operation]string{}
	for op, route := range c.Routes {
		out[op] = route.Model
	}
	return out
}
