package simulation

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

// Driver manages and executes simulation scenarios using employee personas.
type Driver struct {
	cfg      *Config
	client   *Client
	registry *Registry
	logger   *slog.Logger
}

// Summary stores the aggregate results of a simulation execution run.
type Summary struct {
	TotalActions int            `json:"total_actions"`
	Successes    int            `json:"successes"`
	Failures     int            `json:"failures"`
	Duration     time.Duration  `json:"duration"`
	Results      []ActionResult `json:"results"`
}

// NewDriver constructs a simulation Driver using the provided Config.
func NewDriver(cfg *Config) (*Driver, error) {
	if cfg == nil {
		cfg = DefaultConfig()
	}

	if err := cfg.ValidateTarget(); err != nil {
		return nil, fmt.Errorf("simulation configuration invalid: %w", err)
	}

	client, err := NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize simulation client: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	return &Driver{
		cfg:      cfg,
		client:   client,
		registry: NewRegistry(),
		logger:   logger,
	}, nil
}

// Close closes any open client connections and test servers.
func (d *Driver) Close() {
	if d.client != nil {
		d.client.Close()
	}
}

// Registry returns the underlying persona registry.
func (d *Driver) Registry() *Registry {
	return d.registry
}

// AuthenticatePersona executes the automated authentication handshake for the specified persona.
func (d *Driver) AuthenticatePersona(ctx context.Context, p *Persona) error {
	if d.client == nil {
		return fmt.Errorf("simulation client not initialized")
	}
	return d.client.AuthenticatePersona(ctx, p)
}

// Run executes the simulation based on the configured mode and target persona.
func (d *Driver) Run(ctx context.Context) (*Summary, error) {
	startTime := time.Now()
	summary := &Summary{
		Results: make([]ActionResult, 0),
	}

	personasToRun := d.getMatchingPersonas()
	if len(personasToRun) == 0 {
		return summary, fmt.Errorf("no matching personas found for target: %s", d.cfg.TargetPersona)
	}

	d.logger.Info("starting OCI stack simulation drive",
		"mode", d.cfg.Mode,
		"target_persona", d.cfg.TargetPersona,
		"matching_personas", len(personasToRun),
		"iterations", d.cfg.Iterations,
	)

	currentIteration := 0
	for {
		select {
		case <-ctx.Done():
			summary.Duration = time.Since(startTime)
			return summary, ctx.Err()
		default:
		}

		currentIteration++
		d.logger.Info("executing simulation iteration", "iteration", currentIteration)

		for _, p := range personasToRun {
			d.logger.Info("simulating persona day actions", "persona_id", p.ID, "persona_name", p.Name, "role", p.RoleTitle)

			personaCtx := WithPersona(ctx, p)

			// Automated persona authentication handshake hook
			if err := d.client.AuthenticatePersona(personaCtx, p); err != nil {
				d.logger.Error("persona authentication handshake failed", "persona_id", p.ID, "persona_name", p.Name, "error", err)
			}

			for _, act := range p.Actions {
				select {
				case <-ctx.Done():
					summary.Duration = time.Since(startTime)
					return summary, ctx.Err()
				default:
				}

				actionStart := time.Now()
				res, err := act.Execute(personaCtx, d.client)
				if err != nil {
					res = &ActionResult{
						PersonaID:   p.ID,
						PersonaName: p.Name,
						ActionName:  act.Name,
						Success:     false,
						Details:     fmt.Sprintf("Execution error: %v", err),
						Timestamp:   time.Now().UTC(),
					}
				}

				// Mid-iteration 401 Unauthorized resilience: transparently re-authenticate and retry action once
				if (res.StatusCode == http.StatusUnauthorized || strings.Contains(res.Details, "unauthorized")) && !res.Success {
					d.logger.Warn("mid-iteration 401 received, re-authenticating persona", "persona", p.Name, "action", act.Name)
					d.client.ResetSession(p.ID)
					if reauthErr := d.client.AuthenticatePersona(personaCtx, p); reauthErr == nil {
						retryRes, retryErr := act.Execute(personaCtx, d.client)
						if retryErr == nil && retryRes != nil {
							res = retryRes
						}
					}
				}

				summary.TotalActions++
				latencyMS := float64(time.Since(actionStart).Microseconds()) / 1000.0
				if res.Success {
					summary.Successes++
				} else {
					summary.Failures++
					d.logger.Error("persona action failed", "persona", res.PersonaName, "action", res.ActionName, "details", res.Details)
				}
				summary.Results = append(summary.Results, *res)

				if d.cfg.Verbose {
					d.logger.Info("persona action completed",
						"persona", res.PersonaName,
						"action", res.ActionName,
						"success", res.Success,
						"status", res.StatusCode,
						"details", res.Details,
						"latency_ms", latencyMS,
					)
				} else {
					// Emit one compact line per action so success-path latency
					// percentiles stay extractable from worker logs in
					// non-verbose runs (details payloads stay out of the log).
					d.logger.Info("action result",
						"action", res.ActionName,
						"persona", res.PersonaID,
						"success", res.Success,
						"status", res.StatusCode,
						"latency_ms", latencyMS,
					)
				}

				if d.cfg.ActionDelay > 0 {
					time.Sleep(d.cfg.ActionDelay)
				}
			}
		}

		if d.cfg.Mode != "continuous" && d.cfg.Iterations > 0 && currentIteration >= d.cfg.Iterations {
			break
		}
	}

	if d.cfg.FaultScenarios {
		if err := d.testFaultScenarios(ctx); err != nil {
			d.logger.Error("fault scenario tests failed", "error", err)
			return summary, err
		}
	}

	summary.Duration = time.Since(startTime)
	d.logger.Info("simulation drive completed",
		"total_actions", summary.TotalActions,
		"successes", summary.Successes,
		"failures", summary.Failures,
		"duration", summary.Duration,
	)

	return summary, nil
}

func (d *Driver) getMatchingPersonas() []*Persona {
	if strings.EqualFold(d.cfg.TargetPersona, "all") || d.cfg.TargetPersona == "" {
		return d.registry.List()
	}

	if p, ok := d.registry.Get(d.cfg.TargetPersona); ok {
		return []*Persona{p}
	}

	return nil
}
