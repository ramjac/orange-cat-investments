package main

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"os"
	"strconv"

	"os/signal"
	"syscall"

	"github.com/orange-cat-investments/oci/pkg/telemetry"

	"github.com/orange-cat-investments/oci/internal/app/internalbll"
	"github.com/orange-cat-investments/oci/internal/saga"
	wfService "github.com/orange-cat-investments/oci/internal/service/workforce"
	"github.com/orange-cat-investments/oci/pkg/cots/forgejo"
	"github.com/orange-cat-investments/oci/pkg/cots/frappe"
	"github.com/orange-cat-investments/oci/pkg/cots/nextcloud"
	"github.com/orange-cat-investments/oci/pkg/cots/snipeit"
	"github.com/orange-cat-investments/oci/pkg/envelope"
	coreinvestv1 "github.com/orange-cat-investments/oci/pkg/gen/go/core_invest/v1"
	facilitiesv1 "github.com/orange-cat-investments/oci/pkg/gen/go/facilities/v1"
	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
	"github.com/orange-cat-investments/oci/pkg/grpcutil"
	"github.com/orange-cat-investments/oci/pkg/mtls"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
)

func initWorkspaceClient(logger *slog.Logger) wfService.WorkspaceClient {
	ncURL := os.Getenv("NEXTCLOUD_URL")
	ncUser := os.Getenv("NEXTCLOUD_ADMIN_USER")
	ncPass := os.Getenv("NEXTCLOUD_ADMIN_PASS")
	if ncPass == "" {
		ncPass = os.Getenv("NEXTCLOUD_ADMIN_PASSWORD")
	}
	if ncURL == "" || ncUser == "" {
		return nil
	}
	if logger != nil {
		logger.Info("initialized Nextcloud COTS workspace client", "url", ncURL, "admin_user", ncUser)
	}
	return wfService.WorkspaceClient(nextcloud.NewClient(nextcloud.Config{
		BaseURL:       ncURL,
		AdminUser:     ncUser,
		AdminPassword: ncPass,
	}))
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx := context.Background()
	shutdownTelemetry, err := telemetry.InitProvider(ctx, "internal-bll")
	if err != nil {
		logger.Warn("Failed to initialize OpenTelemetry", "error", err)
	}
	if shutdownTelemetry != nil {
		defer func() { _ = shutdownTelemetry() }()
	}
	slog.SetDefault(logger)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8086"
	}

	certFile := os.Getenv("TLS_CERT_FILE")
	keyFile := os.Getenv("TLS_KEY_FILE")
	clientCA := os.Getenv("CLIENT_CA_FILE")
	if clientCA == "" {
		clientCA = os.Getenv("TLS_CA_FILE")
	}

	var serverTLS, clientTLS *tls.Config
	if certFile != "" && keyFile != "" {
		sTLS, err := mtls.NewServerTLSConfig(certFile, keyFile, clientCA)
		if err != nil {
			logger.Error("failed to configure server mTLS in Internal BLL", "error", err)
			os.Exit(1)
		}
		serverTLS = sTLS
		logger.Info("Internal BLL configured with dynamic server mTLS")
		if clientCA != "" {
			cTLS, err := mtls.NewClientTLSConfig(certFile, keyFile, clientCA)
			if err != nil {
				logger.Error("failed to configure client mTLS in Internal BLL", "error", err)
				os.Exit(1)
			}
			clientTLS = cTLS
		}
	}

	wfAddr := os.Getenv("WORKFORCE_GRPC_ADDR")
	if wfAddr == "" {
		wfAddr = os.Getenv("WORKFORCE_API_URL")
	}
	if wfAddr == "" {
		wfAddr = "workforce-api-service.oci-core.svc.cluster.local:50051"
	}
	wfConn, err := grpcutil.Dial(context.Background(), wfAddr, clientTLS)
	if err != nil {
		logger.Error("failed to dial workforce-api", "error", err)
		os.Exit(1)
	}
	defer wfConn.Close()

	facAddr := os.Getenv("FACILITIES_GRPC_ADDR")
	if facAddr == "" {
		facAddr = os.Getenv("FACILITIES_API_URL")
	}
	if facAddr == "" {
		facAddr = "facilities-api-service.oci-core.svc.cluster.local:50052"
	}
	facConn, err := grpcutil.Dial(context.Background(), facAddr, clientTLS)
	if err != nil {
		logger.Error("failed to dial facilities-api", "error", err)
		os.Exit(1)
	}
	defer facConn.Close()

	opsAddr := os.Getenv("OPS_GRPC_ADDR")
	if opsAddr == "" {
		opsAddr = os.Getenv("OPS_API_URL")
	}
	if opsAddr == "" {
		opsAddr = "ops-api-service.oci-core.svc.cluster.local:50054"
	}
	opsConn, err := grpcutil.Dial(context.Background(), opsAddr, clientTLS)
	if err != nil {
		logger.Error("failed to dial ops-api", "error", err)
		os.Exit(1)
	}
	defer opsConn.Close()

	ciAddr := os.Getenv("CORE_INVEST_GRPC_ADDR")
	if ciAddr == "" {
		ciAddr = os.Getenv("CORE_INVEST_API_URL")
	}
	if ciAddr == "" {
		ciAddr = "core-invest-api-service.oci-core.svc.cluster.local:50053"
	}
	ciConn, err := grpcutil.Dial(context.Background(), ciAddr, clientTLS)
	if err != nil {
		logger.Warn("could not connect to core-invest-api", "error", err)
	} else {
		defer ciConn.Close()
	}

	var cfg internalbll.Config
	if ciConn != nil {
		cfg.CoreInvestClient = coreinvestv1.NewCoreInvestServiceClient(ciConn)
	}
	if frappeURL := os.Getenv("FRAPPE_URL"); frappeURL != "" && os.Getenv("FRAPPE_API_KEY") != "" {
		cfg.HRClient = wfService.HRClient(frappe.NewClient(frappe.Config{
			BaseURL:   frappeURL,
			SiteName:  os.Getenv("FRAPPE_SITE_NAME"),
			APIKey:    os.Getenv("FRAPPE_API_KEY"),
			APISecret: os.Getenv("FRAPPE_API_SECRET"),
		}))
		logger.Info("initialized Frappe HR COTS client", "url", frappeURL, "site", os.Getenv("FRAPPE_SITE_NAME"))
	}
	if wsClient := initWorkspaceClient(logger); wsClient != nil {
		cfg.WorkspaceClient = wsClient
	}
	if fgURL := os.Getenv("FORGEJO_URL"); fgURL != "" && os.Getenv("FORGEJO_API_TOKEN") != "" {
		cfg.VCSClient = saga.NewForgejoVCSAdapter(forgejo.NewClient(forgejo.Config{
			BaseURL: fgURL,
			Token:   os.Getenv("FORGEJO_API_TOKEN"),
		}))
		logger.Info("initialized Forgejo COTS VCS client", "url", fgURL)
	}
	if snipeURL := os.Getenv("SNIPEIT_URL"); snipeURL != "" && os.Getenv("SNIPEIT_API_TOKEN") != "" {
		var deployAssetID int64
		if raw := os.Getenv("SNIPEIT_DEPLOY_ASSET_ID"); raw != "" {
			if parsed, parseErr := strconv.ParseInt(raw, 10, 64); parseErr == nil {
				deployAssetID = parsed
			}
		}
		cfg.HardwareClient = saga.NewSnipeITHardwareAdapter(snipeit.NewClient(snipeit.Config{
			BaseURL:        snipeURL,
			APIKey:         os.Getenv("SNIPEIT_API_TOKEN"),
			DefaultAssetID: deployAssetID,
		}))
		logger.Info("initialized Snipe-IT COTS hardware client", "url", snipeURL, "deploy_asset_id", deployAssetID)
	}

	amqpURI := os.Getenv("RABBITMQ_URL")
	if amqpURI == "" {
		amqpURI = os.Getenv("AMQP_URL")
	}
	wmPub := envelope.NewPublisherWithFallback(amqpURI, logger)
	defer func() { _ = wmPub.Close() }()

	bllSrv := internalbll.NewServer(
		workforcev1.NewWorkforceServiceClient(wfConn),
		facilitiesv1.NewFacilitiesServiceClient(facConn),
		opsv1.NewOpsServiceClient(opsConn),
		internalbll.NewEventPublisherFromWatermill(wmPub),
		logger,
		cfg,
	)

	var serverOpts []grpc.ServerOption
	if serverTLS != nil {
		serverOpts = append(serverOpts, grpcutil.WithAllowedPeerSPIFFEIDs(
			grpcutil.AllowedInternalBLLCallers(grpcutil.ResolveNamespace())...,
		)...)
	}
	grpcSrv := grpcutil.NewServer(serverTLS, serverOpts...)
	internalbllv1.RegisterInternalBLLServiceServer(grpcSrv, bllSrv)

	healthSrv := health.NewServer()
	healthSrv.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	healthSrv.SetServingStatus("oci.internal_bll.v1.InternalBLLService", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(grpcSrv, healthSrv)

	lis, err := net.Listen("tcp", ":"+port)
	if err != nil {
		logger.Error("failed to listen", "port", port, "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("Starting Internal Business Logic Layer (internal-bll) gRPC server", "port", port)
		if err := grpcSrv.Serve(lis); err != nil {
			logger.Error("gRPC server stopped", "error", err)
		}
	}()

	<-ctx.Done()
	logger.Info("Shutting down internal-bll gRPC server...")
	grpcSrv.GracefulStop()
}
