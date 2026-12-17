package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/smtp"
	"os"
	"strings"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/orange-cat-investments/oci/pkg/envelope"
)

const defaultSMTPFrom = "noreply@oci.local"

// SMTPNotifier delivers transactional notifications to an in-cluster SMTP relay (Mailpit)
// while strictly redacting recipient PII and message bodies from structured logs (CWE-532).
type SMTPNotifier struct {
	addr    string
	from    string
	logger  *slog.Logger
	timeout time.Duration
}

// NewSMTPNotifierFromEnv constructs an SMTPNotifier when SMTP_HOST is configured, returning nil otherwise.
func NewSMTPNotifierFromEnv(logger *slog.Logger) *SMTPNotifier {
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	if host == "" {
		return nil
	}
	if !strings.Contains(host, ":") {
		host += ":1025"
	}
	from := strings.TrimSpace(os.Getenv("SMTP_FROM"))
	if from == "" {
		from = defaultSMTPFrom
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &SMTPNotifier{
		addr:    host,
		from:    from,
		logger:  logger,
		timeout: 5 * time.Second,
	}
}

// NewSMTPNotifier constructs an SMTPNotifier targeting an explicit host:port address.
func NewSMTPNotifier(addr, from string, logger *slog.Logger) *SMTPNotifier {
	if from == "" {
		from = defaultSMTPFrom
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &SMTPNotifier{
		addr:    strings.TrimSpace(addr),
		from:    from,
		logger:  logger,
		timeout: 5 * time.Second,
	}
}

// SendEmail sends an RFC 5322 plain-text email without logging PII or message body content (CWE-532).
func (n *SMTPNotifier) SendEmail(ctx context.Context, to, subject, body string) error {
	if n == nil || n.addr == "" {
		return nil
	}
	to = strings.TrimSpace(to)
	if to == "" || !strings.Contains(to, "@") {
		return errors.New("valid recipient email is required")
	}

	// Sanitize header values against CRLF injection.
	cleanTo := sanitizeSMTPHeader(to)
	cleanFrom := sanitizeSMTPHeader(n.from)
	cleanSubject := sanitizeSMTPHeader(subject)

	msg := strings.Join([]string{
		fmt.Sprintf("From: %s", cleanFrom),
		fmt.Sprintf("To: %s", cleanTo),
		fmt.Sprintf("Subject: %s", cleanSubject),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"",
		body,
	}, "\r\n")

	dialer := &net.Dialer{Timeout: n.timeout}
	if deadline, ok := ctx.Deadline(); ok {
		dialer.Deadline = deadline
	}
	conn, err := dialer.DialContext(ctx, "tcp", n.addr)
	if err != nil {
		n.logger.Warn("SMTP dial failed",
			"smtp_host", n.addr,
			"recipient_hash", hashRecipient(cleanTo),
			"error", err,
		)
		return fmt.Errorf("smtp dial %s: %w", n.addr, err)
	}

	// The dial timeout only bounds connection setup; a relay that accepts
	// TCP but stalls during the SMTP exchange would otherwise block the
	// handler indefinitely. Bound the whole exchange with the notification
	// timeout (and the context deadline when it is tighter).
	exchangeDeadline := time.Now().Add(n.timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(exchangeDeadline) {
		exchangeDeadline = dl
	}
	_ = conn.SetDeadline(exchangeDeadline)

	hostOnly, _, splitErr := net.SplitHostPort(n.addr)
	if splitErr != nil {
		hostOnly = n.addr
	}
	client, err := smtp.NewClient(conn, hostOnly)
	if err != nil {
		_ = conn.Close()
		return safeSMTPError("smtp client initialization", err)
	}
	// Drop the connection if the context is cancelled mid-exchange instead
	// of leaving it to time out on the relay side.
	canceled := make(chan struct{})
	defer func() {
		close(canceled)
		_ = client.Close()
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-canceled:
		}
	}()

	if err := client.Mail(cleanFrom); err != nil {
		return safeSMTPError("smtp MAIL FROM", err)
	}
	if err := client.Rcpt(cleanTo); err != nil {
		return safeSMTPError("smtp RCPT TO", err)
	}
	w, err := client.Data()
	if err != nil {
		return safeSMTPError("smtp DATA", err)
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		_ = w.Close()
		return safeSMTPError("smtp message write", err)
	}
	if err := w.Close(); err != nil {
		return safeSMTPError("smtp DATA close", err)
	}
	_ = client.Quit()

	// CWE-532: never log raw recipient email, subject financial figures, or body.
	n.logger.Info("transactional email delivered via SMTP",
		"smtp_host", n.addr,
		"recipient_redacted", redactRecipient(cleanTo),
		"recipient_hash", hashRecipient(cleanTo),
	)
	return nil
}

// HandleEmployeeOnboarded sends a welcome onboarding email when an employee onboarding event arrives.
func HandleEmployeeOnboarded(ctx context.Context, logger *slog.Logger, notifier *SMTPNotifier, msg *message.Message) error {
	if notifier == nil {
		return nil
	}
	var env EventEnvelope[envelope.EmployeeOnboardedPayload]
	if err := json.Unmarshal(msg.Payload, &env); err != nil {
		logger.Error("failed to unmarshal employee onboarded event", "uuid", msg.UUID, "error", err)
		return err
	}
	p := env.Payload
	if strings.EqualFold(p.EmployeeType, "feline") {
		return nil
	}
	recipient := strings.TrimSpace(p.Email)
	if recipient == "" {
		// No verified registration contact on the event; skip rather than
		// derive a recipient from the employee's first name.
		logger.Info("skipping onboarding email: event carries no verified employee email", "uuid", msg.UUID)
		return nil
	}

	subject := "Welcome to Orange Cat Investments — Onboarding Checklist Ready"
	body := fmt.Sprintf(
		"Welcome to Orange Cat Investments, %s!\n\nYour employee account (%s) in %s has been provisioned.\nPlease review your onboarding checklist and workstation assignment in the Employee Portal.\n",
		p.FirstName, p.RoleTitle, p.Department,
	)
	if err := notifier.SendEmail(ctx, recipient, subject, body); err != nil {
		// The onboarding itself already committed; the welcome email is a
		// non-critical side effect, so log and ACK instead of dead-lettering
		// the business event (which a re-queue could never redeliver).
		logger.Error("onboarding email not delivered; event acknowledged without it",
			"uuid", msg.UUID,
			"recipient_redacted", redactRecipient(recipient),
			"error", err,
		)
		return nil
	}
	return nil
}

// HandleTradeExecutedEmail sends a trade execution confirmation email to the customer.
func HandleTradeExecutedEmail(ctx context.Context, logger *slog.Logger, notifier *SMTPNotifier, msg *message.Message) error {
	if notifier == nil {
		return nil
	}
	var env EventEnvelope[envelope.TradeExecutedPayload]
	if err := json.Unmarshal(msg.Payload, &env); err != nil {
		logger.Error("failed to unmarshal trade executed event", "uuid", msg.UUID, "error", err)
		return err
	}
	p := env.Payload
	recipient := strings.TrimSpace(p.CustomerEmail)
	if recipient == "" {
		return nil
	}

	subject := fmt.Sprintf("OCI Trade Confirmation: %s %s", strings.ToUpper(p.Side), strings.ToUpper(p.Symbol))
	body := fmt.Sprintf(
		"Your %s order (%s) for %.4f shares of %s was processed at $%.2f (status: %s).\nPortfolio: %s\nExecuted At: %s\n",
		strings.ToUpper(p.Side), p.OrderID, p.Quantity, strings.ToUpper(p.Symbol), p.Price, p.Status, p.PortfolioID, p.ExecutedAt,
	)
	if err := notifier.SendEmail(ctx, recipient, subject, body); err != nil {
		// The trade already executed at the broker; the confirmation email is
		// a non-critical side effect, so log and ACK instead of dead-lettering
		// the business event.
		logger.Error("trade confirmation email not delivered; event acknowledged without it",
			"uuid", msg.UUID,
			"recipient_redacted", redactRecipient(recipient),
			"error", err,
		)
		return nil
	}
	return nil
}

// HandleACHSettledEmail sends an ACH settlement confirmation email when an ACH settlement event arrives.
func HandleACHSettledEmail(ctx context.Context, logger *slog.Logger, notifier *SMTPNotifier, msg *message.Message) error {
	if notifier == nil {
		return nil
	}
	var env EventEnvelope[ACHSettledPayload]
	if err := json.Unmarshal(msg.Payload, &env); err != nil {
		logger.Error("failed to unmarshal ach settled event", "uuid", msg.UUID, "error", err)
		return err
	}
	p := env.Payload
	if p.CustomerID == "" {
		return nil
	}
	// Only a verified address carried on the settlement event qualifies;
	// never derive a recipient from the opaque customer identifier.
	recipient := strings.TrimSpace(p.CustomerEmail)
	if recipient == "" {
		logger.Info("skipping ach settled email: event carries no verified customer email", "uuid", msg.UUID)
		return nil
	}
	subject := "OCI ACH Transfer Settled"
	body := fmt.Sprintf(
		"Your ACH transfer (%s) for portfolio %s has settled ($%.2f) at %s.\n",
		p.TransferID, p.PortfolioID, p.AmountUSD, p.SettledAt.UTC().Format(time.RFC3339),
	)
	if err := notifier.SendEmail(ctx, recipient, subject, body); err != nil {
		// The ACH settlement already committed; the confirmation email is a
		// non-critical side effect, so log and ACK instead of dead-lettering
		// the business event.
		logger.Error("ach settlement email not delivered; event acknowledged without it",
			"uuid", msg.UUID,
			"recipient_redacted", redactRecipient(recipient),
			"error", err,
		)
		return nil
	}
	return nil
}

func sanitizeSMTPHeader(v string) string {
	r := strings.NewReplacer("\r", "", "\n", "")
	return strings.TrimSpace(r.Replace(v))
}

// safeSMTPError converts an SMTP exchange error into an operation-specific
// error without propagating server response text. Rejection responses can
// echo the full recipient address, and wrapping them would forward the
// address into retry and dead-letter logging (CWE-532). Local transport
// errors (timeouts, connection resets) carry no server text and are kept.
func safeSMTPError(op string, err error) error {
	if err == nil {
		return nil
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return fmt.Errorf("%s: %w", op, netErr)
	}
	return fmt.Errorf("%s: relay rejected the exchange", op)
}

func redactRecipient(addr string) string {
	parts := strings.SplitN(addr, "@", 2)
	if len(parts) != 2 || parts[0] == "" {
		return "***"
	}
	return parts[0][:1] + "***@" + parts[1]
}

func hashRecipient(addr string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(addr))))
	return hex.EncodeToString(sum[:8])
}
