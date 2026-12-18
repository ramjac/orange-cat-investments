package telemetry

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var (
	meter metric.Meter

	// Customer Metrics
	InvestorOnboardingCounter metric.Int64Counter
	BankLinkingCounter        metric.Int64Counter

	// Trading Metrics
	OrderExecutionLatency metric.Float64Histogram
	BracketOrderFills     metric.Int64Counter

	// Feline Metrics
	FelineBehavioralEvents    metric.Int64Counter
	FelineInferenceConfidence metric.Float64Histogram
	CareScheduleUpdates       metric.Int64Counter
	EmergencyHoldToggles      metric.Int64Counter

	// Operational & Security Metrics
	PebbleMTTADuration            metric.Float64Histogram
	UpstreamRequestsCounter       metric.Int64Counter
	WAFBlockedRequestsCounter     metric.Int64Counter
	AuthzPolicyEvaluationsCounter metric.Int64Counter
	SPIFFEReloadsCounter          metric.Int64Counter
	SPIFFEAuthDenialsCounter      metric.Int64Counter
	AuditRecordsAppendedCounter   metric.Int64Counter
	AuditChainValidGauge          metric.Int64Gauge
	AuditVerifiedRecordsGauge     metric.Int64Gauge

	// Zoomie Index & Habitat Environmental Metrics
	ZoomieIndexGauge        metric.Float64Gauge
	HabitatTemperatureGauge metric.Float64Gauge
	HabitatHumidityGauge    metric.Float64Gauge
	HabitatLightLuxGauge    metric.Float64Gauge
	HabitatNoiseDBGauge     metric.Float64Gauge
)

func initMetrics(serviceName string) error {
	meter = otel.GetMeterProvider().Meter(serviceName)

	var err error
	InvestorOnboardingCounter, err = meter.Int64Counter("oci.customer.onboarding.total",
		metric.WithDescription("Total number of investor onboarding attempts"),
	)
	if err != nil {
		return err
	}

	BankLinkingCounter, err = meter.Int64Counter("oci.customer.bank_linking.total",
		metric.WithDescription("Total number of bank account linking attempts"),
	)
	if err != nil {
		return err
	}

	OrderExecutionLatency, err = meter.Float64Histogram("oci.trading.order_execution.latency",
		metric.WithDescription("Latency of algorithmic order execution in milliseconds"),
		metric.WithUnit("ms"),
	)
	if err != nil {
		return err
	}

	BracketOrderFills, err = meter.Int64Counter("oci.trading.bracket_order_fills.total",
		metric.WithDescription("Total number of bracket order fills by the Smart Order Router"),
	)
	if err != nil {
		return err
	}

	FelineBehavioralEvents, err = meter.Int64Counter("oci.feline.behavioral_events.total",
		metric.WithDescription("Total throughput of feline behavioral events (e.g. zoomies, perching, napping)"),
	)
	if err != nil {
		return err
	}

	FelineInferenceConfidence, err = meter.Float64Histogram("oci.feline.inference.confidence",
		metric.WithDescription("Confidence score distribution for feline behavioral inference"),
	)
	if err != nil {
		return err
	}

	CareScheduleUpdates, err = meter.Int64Counter("oci.feline.care_schedule_updates.total",
		metric.WithDescription("Frequency of feline care schedule updates"),
	)
	if err != nil {
		return err
	}

	EmergencyHoldToggles, err = meter.Int64Counter("oci.feline.emergency_hold_toggles.total",
		metric.WithDescription("Frequency of emergency medical trading hold toggles"),
	)
	if err != nil {
		return err
	}

	PebbleMTTADuration, err = meter.Float64Histogram("oci.operational.pebble_mtta.duration",
		metric.WithDescription("Mean Time To Acknowledge (MTTA) duration for wearable on-call alerts"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return err
	}

	UpstreamRequestsCounter, err = meter.Int64Counter("oci.upstream.requests.total",
		metric.WithDescription("Total number of outbound requests to external bank and broker providers"),
	)
	if err != nil {
		return err
	}

	WAFBlockedRequestsCounter, err = meter.Int64Counter("oci.waf.blocked_requests.total",
		metric.WithDescription("Total number of HTTP requests blocked by the Coraza OWASP CRS WAF middleware"),
	)
	if err != nil {
		return err
	}

	AuthzPolicyEvaluationsCounter, err = meter.Int64Counter("oci.authz.policy_evaluations.total",
		metric.WithDescription("Total number of embedded OPA policy evaluations by policy, action, and decision"),
	)
	if err != nil {
		return err
	}

	SPIFFEReloadsCounter, err = meter.Int64Counter("oci.pki.spiffe_reloads.total",
		metric.WithDescription("Total dynamic X.509-SVID and CA trust bundle reloads from tmpfs"),
	)
	if err != nil {
		return err
	}

	SPIFFEAuthDenialsCounter, err = meter.Int64Counter("oci.pki.spiffe_auth_denials.total",
		metric.WithDescription("Total gRPC mTLS peer SPIFFE URI SAN authorization denials"),
	)
	if err != nil {
		return err
	}

	AuditRecordsAppendedCounter, err = meter.Int64Counter("oci.audit.records_appended.total",
		metric.WithDescription("Total records appended to ops.audit_logs"),
	)
	if err != nil {
		return err
	}

	AuditChainValidGauge, err = meter.Int64Gauge("oci.audit.chain_valid",
		metric.WithDescription("Cryptographic hash-chain validity status of ops.audit_logs (1=valid, 0=broken)"),
	)
	if err != nil {
		return err
	}

	AuditVerifiedRecordsGauge, err = meter.Int64Gauge("oci.audit.verified_records",
		metric.WithDescription("Number of verified records in ops.audit_logs"),
	)
	if err != nil {
		return err
	}

	ZoomieIndexGauge, err = meter.Float64Gauge("oci.feline.zoomie_index",
		metric.WithDescription("Current feline behavioral momentum Zoomie Index score (0-100)"),
	)
	if err != nil {
		return err
	}

	HabitatTemperatureGauge, err = meter.Float64Gauge("oci.habitat.temperature_celsius",
		metric.WithDescription("Habitat environmental temperature in Celsius"),
	)
	if err != nil {
		return err
	}

	HabitatHumidityGauge, err = meter.Float64Gauge("oci.habitat.humidity_percent",
		metric.WithDescription("Habitat relative humidity percentage"),
	)
	if err != nil {
		return err
	}

	HabitatLightLuxGauge, err = meter.Float64Gauge("oci.habitat.light_lux",
		metric.WithDescription("Habitat ambient light intensity in Lux"),
	)
	if err != nil {
		return err
	}

	HabitatNoiseDBGauge, err = meter.Float64Gauge("oci.habitat.noise_db",
		metric.WithDescription("Habitat ambient acoustic level in decibels"),
	)
	if err != nil {
		return err
	}

	return nil
}

func RecordOnboardingAttempt(ctx context.Context, success bool) {
	if InvestorOnboardingCounter != nil {
		InvestorOnboardingCounter.Add(ctx, 1, metric.WithAttributes(attribute.Bool("success", success)))
	}
}

func RecordBankLinkingAttempt(ctx context.Context, success bool) {
	if BankLinkingCounter != nil {
		BankLinkingCounter.Add(ctx, 1, metric.WithAttributes(attribute.Bool("success", success)))
	}
}

func RecordOrderExecutionLatency(ctx context.Context, latencyMs float64) {
	if OrderExecutionLatency != nil {
		OrderExecutionLatency.Record(ctx, latencyMs)
	}
}

func RecordBracketOrderFill(ctx context.Context) {
	if BracketOrderFills != nil {
		BracketOrderFills.Add(ctx, 1)
	}
}

func RecordFelineBehavioralEvent(ctx context.Context, eventType string) {
	if FelineBehavioralEvents != nil {
		FelineBehavioralEvents.Add(ctx, 1, metric.WithAttributes(attribute.String("event_type", eventType)))
	}
}

func RecordFelineInferenceConfidence(ctx context.Context, confidence float64) {
	if FelineInferenceConfidence != nil {
		FelineInferenceConfidence.Record(ctx, confidence)
	}
}

func RecordCareScheduleUpdate(ctx context.Context) {
	if CareScheduleUpdates != nil {
		CareScheduleUpdates.Add(ctx, 1)
	}
}

func RecordEmergencyHoldToggle(ctx context.Context) {
	if EmergencyHoldToggles != nil {
		EmergencyHoldToggles.Add(ctx, 1)
	}
}

func RecordPebbleMTTA(ctx context.Context, durationSec float64) {
	if PebbleMTTADuration != nil {
		PebbleMTTADuration.Record(ctx, durationSec)
	}
}

func RecordUpstreamRequest(ctx context.Context, service, status string) {
	if UpstreamRequestsCounter != nil {
		UpstreamRequestsCounter.Add(ctx, 1,
			metric.WithAttributes(
				attribute.String("service", service),
				attribute.String("status", status),
			),
		)
	}
}

// RecordWAFBlockedRequest increments oci.waf.blocked_requests.total when a request is rejected by the Coraza WAF middleware.
func RecordWAFBlockedRequest(ctx context.Context, ruleID, category, target string) {
	if WAFBlockedRequestsCounter != nil {
		WAFBlockedRequestsCounter.Add(ctx, 1,
			metric.WithAttributes(
				attribute.String("rule_id", ruleID),
				attribute.String("category", category),
				attribute.String("target", target),
			),
		)
	}
}

// RecordAuthzPolicyEvaluation increments oci.authz.policy_evaluations.total for embedded OPA allow/deny decisions.
func RecordAuthzPolicyEvaluation(ctx context.Context, policyName, action, decision string) {
	if AuthzPolicyEvaluationsCounter != nil {
		AuthzPolicyEvaluationsCounter.Add(ctx, 1,
			metric.WithAttributes(
				attribute.String("policy", policyName),
				attribute.String("action", action),
				attribute.String("decision", decision),
			),
		)
	}
}

// RecordSPIFFEReload increments oci.pki.spiffe_reloads.total on dynamic SVID or CA bundle hot-reloads.
func RecordSPIFFEReload(ctx context.Context, kind, status string) {
	if SPIFFEReloadsCounter != nil {
		SPIFFEReloadsCounter.Add(ctx, 1,
			metric.WithAttributes(
				attribute.String("kind", kind),
				attribute.String("status", status),
			),
		)
	}
}

// RecordSPIFFEAuthDenial increments oci.pki.spiffe_auth_denials.total when a gRPC peer fails SPIFFE URI SAN authorization.
func RecordSPIFFEAuthDenial(ctx context.Context) {
	if SPIFFEAuthDenialsCounter != nil {
		SPIFFEAuthDenialsCounter.Add(ctx, 1)
	}
}

// RecordAuditAppend increments oci.audit.records_appended.total when an entry is persisted to ops.audit_logs.
func RecordAuditAppend(ctx context.Context, action string) {
	if AuditRecordsAppendedCounter != nil {
		AuditRecordsAppendedCounter.Add(ctx, 1, metric.WithAttributes(attribute.String("action", action)))
	}
}

// RecordAuditChainVerification updates ops.audit_logs hash-chain integrity gauges.
func RecordAuditChainVerification(ctx context.Context, valid bool, verifiedRecords int64) {
	if AuditChainValidGauge != nil {
		var val int64
		if valid {
			val = 1
		}
		AuditChainValidGauge.Record(ctx, val)
	}
	if AuditVerifiedRecordsGauge != nil {
		AuditVerifiedRecordsGauge.Record(ctx, verifiedRecords)
	}
}

// RecordZoomieIndex records the latest calculated feline behavioral Zoomie Index score.
func RecordZoomieIndex(ctx context.Context, score float64) {
	if ZoomieIndexGauge != nil {
		ZoomieIndexGauge.Record(ctx, score)
	}
}

// RecordHabitatEnvironment records habitat HVAC temperature, humidity, light intensity, and noise level gauges.
func RecordHabitatEnvironment(ctx context.Context, zoneID string, tempC, humidityPct, lux, noiseDB float64) {
	attrs := metric.WithAttributes(attribute.String("zone_id", zoneID))
	if HabitatTemperatureGauge != nil {
		HabitatTemperatureGauge.Record(ctx, tempC, attrs)
	}
	if HabitatHumidityGauge != nil {
		HabitatHumidityGauge.Record(ctx, humidityPct, attrs)
	}
	if HabitatLightLuxGauge != nil {
		HabitatLightLuxGauge.Record(ctx, lux, attrs)
	}
	if HabitatNoiseDBGauge != nil {
		HabitatNoiseDBGauge.Record(ctx, noiseDB, attrs)
	}
}
