package di

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	backendorganizationv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/organization/v1/organizationv1connect"
	backenduserv1connect "buf.build/gen/go/liverty-music/schema/connectrpc/go/v2/liverty_music/rpc/backend/user/v1/userv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/grpchealth/v2"

	"github.com/liverty-music/backend/internal/adapter/rpc"
	"github.com/liverty-music/backend/internal/infrastructure/server"
	infrazitadel "github.com/liverty-music/backend/internal/infrastructure/zitadel"
	"github.com/liverty-music/backend/internal/infrastructure/zitadel/route"
	"github.com/liverty-music/backend/internal/usecase"
	"github.com/liverty-music/backend/pkg/config"
	"github.com/liverty-music/backend/pkg/shutdown"
	"github.com/liverty-music/backend/pkg/telemetry"
	"github.com/pannpers/go-logging/logging"
)

// IdentityApp is the identity service: the only backend process that holds
// identity-provider credentials. It has no database and no messaging. Each
// calling workload has its own listener, which serves only the procedures
// that workload uses, and another listener serves the health check.
type IdentityApp struct {
	// WorkflowWorkerServer serves the workflow worker's procedures.
	WorkflowWorkerServer *server.ConnectServer
	// AdminConsoleAPIServer serves the admin console API's procedures.
	AdminConsoleAPIServer *server.ConnectServer
	// FanAPIServer serves the fan API's procedures.
	FanAPIServer *server.ConnectServer
	// HealthServer serves the gRPC health check for the kubelet probes.
	HealthServer *server.ConnectServer
	// Health reports readiness; the entry point sets it ready once every
	// listener is bound.
	Health          *rpc.ProcessHealthCheckHandler
	Logger          *logging.Logger
	ShutdownTimeout time.Duration
}

// WorkflowWorkerProcedures are the identity-service procedures the workflow
// worker may call: verification codes, passkey registration links, the identity
// removal of a fan whose account is being removed, and the Organization removal
// of an Organizer that is being deleted.
var WorkflowWorkerProcedures = []string{
	backenduserv1connect.UserServiceSendEmailVerificationProcedure,
	backenduserv1connect.UserServiceResendEmailVerificationProcedure,
	backenduserv1connect.UserServiceIssuePasskeyRegistrationLinkProcedure,
	backenduserv1connect.UserServiceSetIdentityEmailProcedure,
	backenduserv1connect.UserServiceDeleteIdentityProcedure,
	backendorganizationv1connect.OrganizationServiceGetProcedure,
	backendorganizationv1connect.OrganizationServiceDeleteProcedure,
}

// AdminConsoleAPIProcedures are the identity-service procedures the admin
// console API may call: Organizers' Organizations.
var AdminConsoleAPIProcedures = []string{
	backendorganizationv1connect.OrganizationServiceCreateProcedure,
	backendorganizationv1connect.OrganizationServiceGetProcedure,
	backendorganizationv1connect.OrganizationServiceProvisionProcedure,
	backendorganizationv1connect.OrganizationServiceDeactivateIdentitiesProcedure,
}

// FanAPIProcedures are the identity-service procedures the fan API may call:
// confirming an email address with the code from its verification email.
var FanAPIProcedures = []string{
	backenduserv1connect.UserServiceVerifyEmailProcedure,
}

// identityHandlers builds the identity-provider clients and returns the
// handlers of the identity service's UserService and OrganizationService.
func identityHandlers(ctx context.Context, cfg *config.IdentityConfig, logger *logging.Logger) ([]server.RPCHandlerFunc, error) {
	signIn, err := route.New(cfg.IssuerURL, cfg.ZitadelInternalURL)
	if err != nil {
		return nil, err
	}
	emailVerifier, err := infrazitadel.NewEmailVerifier(ctx, signIn, cfg.ZitadelMachineKeyForBackendAppPath, logger)
	if err != nil {
		return nil, fmt.Errorf("create zitadel email verifier: %w", err)
	}
	identityRemover, err := infrazitadel.NewIdentityRemover(ctx, signIn, cfg.ZitadelMachineKeyForBackendAppPath, logger)
	if err != nil {
		return nil, fmt.Errorf("create zitadel identity remover: %w", err)
	}
	identityEmails, err := infrazitadel.NewIdentityEmailSetter(ctx, signIn, cfg.ZitadelMachineKeyForBackendAppPath, logger)
	if err != nil {
		return nil, fmt.Errorf("create zitadel identity email setter: %w", err)
	}
	passkeyLinks, err := infrazitadel.NewPasskeyRegistrationLinkIssuer(ctx, signIn, cfg.ZitadelMachineKeyForFanPasskeyRecoveryPath, logger)
	if err != nil {
		return nil, fmt.Errorf("create zitadel passkey registration link issuer: %w", err)
	}
	organizations, err := infrazitadel.NewOrganizationRepository(ctx, signIn, cfg.ZitadelMachineKeyForOrganizerProvisionerPath, cfg.OrganizerConsoleProjectID, logger)
	if err != nil {
		return nil, fmt.Errorf("create organization repository: %w", err)
	}

	// Both services are mounted on every caller's listener; each listener's allowlist
	// decides what its caller reaches, so an operation outside the caller's
	// set is refused with PermissionDenied instead of looking unimplemented.
	return []server.RPCHandlerFunc{
		func(s *connect.Server) {
			backenduserv1connect.RegisterUserServiceHandler(s, rpc.NewBackendUserHandler(usecase.NewIdentityUserUseCase(emailVerifier, passkeyLinks, identityRemover, identityEmails)))
		},
		func(s *connect.Server) {
			backendorganizationv1connect.RegisterOrganizationServiceHandler(s, rpc.NewBackendOrganizationHandler(usecase.NewIdentityOrganizationUseCase(organizations)))
		},
	}, nil
}

// InitializeIdentityApp creates the identity service with its
// identity-provider clients. Building the clients makes no network request,
// so the service starts while the identity provider is down.
func InitializeIdentityApp(ctx context.Context) (*IdentityApp, error) {
	cfg, err := config.Load[config.IdentityConfig]()
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	logger, err := provideLogger(cfg.Logging)
	if err != nil {
		return nil, err
	}
	shutdown.Init(logger)

	telemetryCloser, err := telemetry.SetupTelemetry(ctx, cfg.Telemetry, cfg.Environment, logger)
	if err != nil {
		return nil, err
	}

	handlers, err := identityHandlers(ctx, cfg, logger)
	if err != nil {
		return nil, err
	}
	listener := func(port int) server.BackendServerSettings {
		return server.BackendServerSettings{Host: cfg.Listeners.Host, Port: port, HandlerTimeout: cfg.Listeners.HandlerTimeout}
	}
	workflowWorkerSrv := server.NewBackendServer(listener(cfg.Listeners.WorkflowWorkerPort), logger, WorkflowWorkerProcedures, handlers...)
	adminConsoleAPISrv := server.NewBackendServer(listener(cfg.Listeners.AdminConsoleAPIPort), logger, AdminConsoleAPIProcedures, handlers...)
	fanAPISrv := server.NewBackendServer(listener(cfg.Listeners.FanAPIPort), logger, FanAPIProcedures, handlers...)

	health := rpc.NewProcessHealthCheckHandler()
	healthSrv := server.NewHealthCheckServer(listener(cfg.Listeners.HealthPort), logger, func(s *connect.Server) {
		grpchealth.Register(s, health)
	})

	shutdown.AddDrainPhase(health, workflowWorkerSrv, adminConsoleAPISrv, fanAPISrv, healthSrv)
	shutdown.AddObservePhase(telemetryCloser)
	startGoroutineLeakDetection(ctx, cfg.GoroutineLeak, cfg.Telemetry.ServiceName, logger)

	logger.Info(ctx, "identity service initialized",
		slog.Int("workflow_worker_port", cfg.Listeners.WorkflowWorkerPort),
		slog.Int("admin_console_api_port", cfg.Listeners.AdminConsoleAPIPort),
		slog.Int("fan_api_port", cfg.Listeners.FanAPIPort),
		slog.Int("health_port", cfg.Listeners.HealthPort),
	)

	return &IdentityApp{
		WorkflowWorkerServer:  workflowWorkerSrv,
		AdminConsoleAPIServer: adminConsoleAPISrv,
		FanAPIServer:          fanAPISrv,
		HealthServer:          healthSrv,
		Health:                health,
		Logger:                logger,
		ShutdownTimeout:       cfg.ShutdownTimeout,
	}, nil
}
