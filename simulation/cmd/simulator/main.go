package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/orange-cat-investments/oci/simulation"
)

func main() {
	var (
		bffURL       = flag.String("bff-url", "", "Base URL for OCI Employee BFF")
		custBFFURL   = flag.String("cust-bff-url", "", "Base URL for OCI Customer BFF")
		forgejoURL   = flag.String("forgejo-url", "", "Base URL for Forgejo Git repository host")
		mailpitURL   = flag.String("mailpit-url", "", "Base URL for Mailpit REST inspection API")
		brokerURL    = flag.String("broker-url", "", "Base URL for Mock Broker API")
		bankURL      = flag.String("bank-url", "", "Base URL for Mock Bank API")
		mode         = flag.String("mode", "live", "Simulation mode: 'live', 'step', 'continuous'")
		persona      = flag.String("persona", "all", "Target persona ID or Name (or 'all')")
		iterations   = flag.Int("iterations", 1, "Number of daily simulation loops to perform")
		delayMs      = flag.Int("delay", 100, "Pause delay between actions in milliseconds")
		verbose      = flag.Bool("verbose", true, "Print detailed logs for each action execution")
		listPersonas = flag.Bool("list-personas", false, "List all registered employee personas and exit")
		seedSearch     = flag.Bool("seed-search", false, "Seed Meilisearch indexes with development fixtures before running simulation")
		seedSearchOnly = flag.Bool("seed-search-only", false, "Seed Meilisearch indexes with development fixtures and exit without running persona actions")
		meiliURL     = flag.String("meili-url", "", "Meilisearch Base URL for search seeding (default from MEILISEARCH_URL or http://localhost:7700)")
		tokensFile   = flag.String("tokens-file", "", "Path to saved tokens and session state JSON file for persistent runs")
		forgejoToken = flag.String("forgejo-token", "", "Forgejo REST API authentication token override")
		eliseToken   = flag.String("forgejo-elise-token", "", "Forgejo REST API token override for Elise Dev")
		marcusToken   = flag.String("forgejo-marcus-token", "", "Forgejo REST API token override for Marcus Lead")
		validateFlags = flag.Bool("validate-flags", false, "Validate flags and exit immediately")
		faultScenarios = flag.Bool("fault-scenarios", false, "Inject faults to -dev mock endpoints, assert BFF errors, and reset")
		caCert        = flag.String("ca-cert", "", "Path to PEM root CA certificate bundle for strict HTTPS verification (or set OCI_CA_CERT_FILE)")
	)

	flag.Parse()

	if *validateFlags {
		os.Exit(0)
	}

	if *seedSearch || *seedSearchOnly {
		mURL := *meiliURL
		if mURL == "" {
			mURL = os.Getenv("MEILISEARCH_URL")
		}
		if mURL == "" {
			mURL = "http://localhost:7700"
		}
		mKey := os.Getenv("MEILI_MASTER_KEY")
		if err := simulation.SeedSearchFixtures(context.Background(), mURL, mKey); err != nil {
			log.Printf("Warning: failed to seed Meilisearch fixtures: %v", err)
			if *seedSearchOnly {
				os.Exit(1)
			}
		} else {
			log.Printf("Successfully seeded Meilisearch development fixtures to %s", mURL)
			if *seedSearchOnly {
				os.Exit(0)
			}
		}
	}

	if *listPersonas {
		registry := simulation.NewRegistry()
		fmt.Println("Registered Orange Cat Investments (OCI) Employee Personas:")
		fmt.Println("=========================================================")
		for _, p := range registry.List() {
			fmt.Printf("- %s (%s)\n  Type: %s | Title: %s\n  Department: %s | Actions: %d\n",
				p.Name, p.ID, p.Type, p.RoleTitle, p.Department, len(p.Actions))
		}
		os.Exit(0)
	}

	resolvedBFF, resolvedCustBFF, resolvedForgejo := simulation.ResolveRoutingURLs(*bffURL, *custBFFURL, *forgejoURL)
	resolvedBroker, resolvedBank := simulation.ResolveExternalURLs(*brokerURL, *bankURL)
	resolvedMailpit := simulation.ResolveMailpitURL(*mailpitURL, resolvedBFF)

	cfg := &simulation.Config{
		EmployeeBFFURL:     resolvedBFF,
		CustomerBFFURL:     resolvedCustBFF,
		ForgejoURL:         resolvedForgejo,
		MailpitURL:         resolvedMailpit,
		BrokerURL:          resolvedBroker,
		BankURL:            resolvedBank,
		TokensFile:         *tokensFile,
		ForgejoToken:       *forgejoToken,
		ForgejoEliseToken:  *eliseToken,
		ForgejoMarcusToken: *marcusToken,
		Mode:               *mode,
		TargetPersona:      *persona,
		Iterations:         *iterations,
		ActionDelay:        time.Duration(*delayMs) * time.Millisecond,
		Verbose:            *verbose,
		FaultScenarios:     *faultScenarios,
		CACertFile:         *caCert,
	}

	driver, err := simulation.NewDriver(cfg)
	if err != nil {
		log.Fatalf("Failed to create simulation driver: %v", err)
	}
	defer driver.Close()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	summary, err := driver.Run(ctx)
	if err != nil && err != context.Canceled {
		log.Fatalf("Simulation execution error: %v", err)
	}

	fmt.Println("\n================ Simulation Execution Summary ================")
	fmt.Printf("Total Actions Executed : %d\n", summary.TotalActions)
	fmt.Printf("Successful Actions     : %d\n", summary.Successes)
	fmt.Printf("Failed Actions         : %d\n", summary.Failures)
	fmt.Printf("Total Elapsed Time     : %s\n", summary.Duration)
	fmt.Println("==============================================================")
}
