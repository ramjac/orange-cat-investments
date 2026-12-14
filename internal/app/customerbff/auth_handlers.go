package customerbff

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/orange-cat-investments/oci/pkg/telemetry"

	cachevalkey "github.com/orange-cat-investments/oci/pkg/cache/valkey"
	customerbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/customer_bll/v1"
	"github.com/orange-cat-investments/oci/pkg/httputil"
	"github.com/orange-cat-investments/oci/pkg/session"
)

func (b *CustomerBFF) handleHealthCheck(w http.ResponseWriter, r *http.Request) {
	httputil.HealthzHandler(w, r)
}

func (b *CustomerBFF) handleGetCSRFToken(w http.ResponseWriter, r *http.Request) {
	session.CSRFTokenHandler("csrf_token")(w, r)
}

func (b *CustomerBFF) handleLogin(w http.ResponseWriter, r *http.Request) {
	// Production invariant: self-asserted login is forbidden; identity comes
	// exclusively from the ZITADEL OIDC Authorization Code + PKCE flow.
	if b.isProd {
		httputil.WriteError(w, http.StatusForbidden, "forbidden: self-asserted login is disabled in production; authenticate through ZITADEL OIDC (/api/v1/customer/auth/oidc/login)")
		return
	}

	var req struct {
		Persona    string `json:"persona"`
		CustomerID string `json:"customer_id"`
		Name       string `json:"name"`
		Email      string `json:"email"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	var custID, name, email string

	if req.CustomerID != "" {
		custID = req.CustomerID
		name = req.Name
		email = req.Email
	} else if req.Email != "" {
		email = req.Email
		name = req.Name
		if name == "" {
			parts := strings.Split(email, "@")
			name = parts[0]
		}
		custID = fmt.Sprintf("cust-%s", strings.ReplaceAll(name, " ", "-"))
	} else if req.Persona != "" {
		custID = fmt.Sprintf("cust-%s", req.Persona)
		name = req.Persona
		email = fmt.Sprintf("%s@oci.local", req.Persona)
	} else {
		httputil.WriteError(w, http.StatusBadRequest, "customer_id or email is required")
		return
	}

	// Only query customer portfolio from Customer BLL to resolve customer name when name is unset,
	// bounded to 2s so upstream broker slowdowns never block customer login.
	if name == "" && b.bllClient != nil {
		lookupCtx, lookupCancel := context.WithTimeout(r.Context(), 2*time.Second)
		p, err := b.bllClient.GetPortfolio(lookupCtx, &customerbllv1.GetPortfolioRequest{CustomerID: custID})
		lookupCancel()
		if err != nil {
			b.log().Warn("customer-bll GetPortfolio name lookup failed during login", "customer_id", custID, "error", err)
		} else if p != nil && p.CustomerName != "" {
			name = p.CustomerName
		}
	}
	if name == "" {
		name = custID
	}
	if email == "" {
		email = fmt.Sprintf("%s@oci.local", custID)
	}

	sess, err := b.sessions.Create(custID, name, email)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "failed to create session")
		return
	}

	// Set session cookies
	b.setCustomerSessionCookies(w, sess)

	csrfToken, err := session.GenerateRandomToken(16)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "failed to generate csrf token")
		return
	}
	session.SetCSRFCookie(w, "csrf_token", csrfToken)
	w.Header().Set("X-CSRF-Token", csrfToken)

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "authenticated",
		"session":    sess,
		"csrf_token": csrfToken,
	})
}

func (b *CustomerBFF) handleLogout(w http.ResponseWriter, r *http.Request) {
	sess := b.sessionFromRequest(r)
	var idTokenHint string
	if sess != nil {
		if bundle, ok := b.oidcTokens.Tokens(r.Context(), sess.SessionID); ok && bundle != nil {
			idTokenHint = bundle.IDToken
		}
		b.sessions.Delete(sess.SessionID)
		b.oidcTokens.DeleteTokens(r.Context(), sess.SessionID)
	}
	b.clearCustomerSessionCookies(w)

	resp := map[string]string{"status": "logged_out"}
	if b.oidcConfig.Enabled() {
		// RP-initiated logout endpoint: the frontend can navigate here to also
		// terminate the ZITADEL IdP session.
		resp["logout_url"] = b.oidcConfig.endSessionURL(idTokenHint, strings.TrimRight(b.oidcConfig.PublicURL, "/")+"/")
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

func (b *CustomerBFF) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FullName        string `json:"full_name"`
		Email           string `json:"email"`
		Password        string `json:"password"`
		BankPublicToken string `json:"bank_public_token,omitempty"`
		TargetFund      string `json:"target_fund,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if len(req.Password) < 8 {
		httputil.WriteError(w, http.StatusBadRequest, "password must be at least 8 characters long")
		return
	}

	if b.bllClient == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "customer bll service unavailable")
		return
	}

	resp, err := b.bllClient.RegisterCustomer(r.Context(), &customerbllv1.RegisterCustomerRequest{
		FullName:        req.FullName,
		Email:           req.Email,
		Password:        req.Password,
		BankPublicToken: req.BankPublicToken,
		TargetFund:      req.TargetFund,
	})
	if err != nil {
		if req.BankPublicToken != "" {
			telemetry.RecordBankLinkingAttempt(r.Context(), false)
		}
		b.handleGRPCError(w, "RegisterCustomer", err, http.StatusBadRequest)
		return
	}
	if req.BankPublicToken != "" {
		telemetry.RecordBankLinkingAttempt(r.Context(), true)
	}

	custID := req.Email
	name := req.FullName
	email := req.Email
	if resp.Result != nil {
		if resp.Result.CustomerID != "" {
			custID = resp.Result.CustomerID
		}
		if resp.Result.Name != "" {
			name = resp.Result.Name
		}
		if resp.Result.Email != "" {
			email = resp.Result.Email
		}
	}

	sess, err := b.sessions.Create(custID, name, email)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "failed to create customer session")
		return
	}

	// Set session cookies
	b.setCustomerSessionCookies(w, sess)

	csrfToken, err := session.GenerateRandomToken(16)
	if err == nil {
		session.SetCSRFCookie(w, "csrf_token", csrfToken)
		w.Header().Set("X-CSRF-Token", csrfToken)
	}

	httputil.WriteJSON(w, http.StatusCreated, map[string]any{
		"status":     "registered",
		"session":    sess,
		"csrf_token": csrfToken,
		"result":     resp.Result,
	})
}

func (b *CustomerBFF) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sess := CustomerFromContext(r.Context())
	if sess == nil {
		httputil.WriteError(w, http.StatusUnauthorized, "no active session")
		return
	}
	httputil.WriteJSON(w, http.StatusOK, sess)
}

func (b *CustomerBFF) handleCloseAccount(w http.ResponseWriter, r *http.Request) {
	sess := CustomerFromContext(r.Context())
	if sess == nil {
		httputil.WriteError(w, http.StatusUnauthorized, "unauthorized: valid customer session required")
		return
	}

	var req struct {
		PortfolioID          string `json:"portfolio_id"`
		DestinationAccountID string `json:"destination_bank_account_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	if b.bllClient == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "customer bll service unavailable")
		return
	}

	res, err := b.bllClient.CloseAccount(r.Context(), &customerbllv1.CloseAccountRequest{
		CustomerID:           sess.CustomerID,
		PortfolioID:          req.PortfolioID,
		DestinationAccountID: req.DestinationAccountID,
	})
	if err != nil {
		b.handleGRPCError(w, "CloseAccount", err, http.StatusBadRequest)
		return
	}

	if b.cache != nil {
		_ = b.cache.Delete(r.Context(), cachevalkey.KeyPortfolio(sess.CustomerID), cachevalkey.KeyOrders(sess.CustomerID))
	}

	respMap := map[string]any{
		"customer_id":             res.Result.CustomerID,
		"portfolio_id":            res.Result.PortfolioID,
		"account_status":          res.Result.AccountStatus,
		"liquidated_proceeds":     res.Result.LiquidatedProceeds,
		"final_cash_withdrawn":    res.Result.FinalCashWithdrawn,
		"ach_withdrawal_transfer": res.Result.ACHWithdrawalTransfer,
		"transfer_id":             res.Result.ACHWithdrawalTransfer,
		"destination_account_id":  res.Result.DestinationAccountID,
		"cancelled_dca_schedules": res.Result.CancelledDCASchedules,
		"message":                 res.Result.Message,
		"closed_at":               res.Result.ClosedAt,
	}
	httputil.WriteJSON(w, http.StatusOK, respMap)
}
