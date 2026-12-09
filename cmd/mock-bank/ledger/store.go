package ledger

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	ErrAccountNotFound   = errors.New("bank account not found")
	ErrInsufficientFunds = errors.New("insufficient funds (R01)")
	ErrInvalidAmount     = errors.New("transfer amount must be greater than zero")
	ErrTransferNotFound  = errors.New("transfer not found")
	ErrInvalidToken      = errors.New("invalid or expired token")
	ErrCustodyNotFound   = errors.New("custody account not found")
)

const (
	DefaultCustodyAccountID = "acc_oci_custody_001"

	// Canonical seeded customer owners. Phase 12 (7.52): these UUIDs match
	// core_invest.investment_portfolios.customer_id (UUID column, "ZITADEL
	// Subject / External Customer ID") in the SQL bootstrap seeds and the
	// customer portal login identity, so bank-account lookups keyed by the
	// BFF session customer ID never drift from ledger ownership.
	DefaultArthurOwnerID = "018e0000-0000-7000-8000-000000000099"
	DefaultChloeOwnerID  = "018e0000-0000-7000-8000-000000000098"
)

// LedgerStore holds ephemeral in-memory state for bank accounts and ACH transfers.
type LedgerStore struct {
	mu               sync.RWMutex
	accounts         map[string]*BankAccount
	transfers        map[string]*ACHTransfer
	linkTokens       map[string]*LinkToken
	accessTokens     map[string]*AccessToken
	custodyAccountID string
	autoReplenish    bool
}

// SetAutoReplenish enables ceiling-bounded replenishment for sustained load tests:
// when a debit no larger than an account's seeded available balance would be
// rejected for insufficient funds, the available balance is first restored to the
// seed baseline. Debits above the seed ceiling (e.g. the Chloe NSF scenario)
// still fail with R01. Disabled by default.
func (s *LedgerStore) SetAutoReplenish(enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.autoReplenish = enabled
}

// NewLedgerStore creates a new thread-safe in-memory ledger store.
func NewLedgerStore() *LedgerStore {
	store := &LedgerStore{
		accounts:         make(map[string]*BankAccount),
		transfers:        make(map[string]*ACHTransfer),
		linkTokens:       make(map[string]*LinkToken),
		accessTokens:     make(map[string]*AccessToken),
		custodyAccountID: DefaultCustodyAccountID,
	}
	store.Seed()
	return store
}

// GetAccount retrieves a bank account by ID.
func (s *LedgerStore) GetAccount(accountID string) (*BankAccount, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	acc, exists := s.accounts[accountID]
	if !exists {
		return nil, ErrAccountNotFound
	}
	cp := *acc
	return &cp, nil
}

// GetAccountsByIDs retrieves bank accounts matching a slice of account IDs.
func (s *LedgerStore) GetAccountsByIDs(accountIDs []string) []*BankAccount {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]*BankAccount, 0, len(accountIDs))
	for _, id := range accountIDs {
		if acc, ok := s.accounts[id]; ok {
			cp := *acc
			result = append(result, &cp)
		}
	}
	return result
}

// GetAccountsByOwner retrieves all bank accounts owned by a given persona/customer ID.
func (s *LedgerStore) GetAccountsByOwner(ownerID string) []*BankAccount {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []*BankAccount
	for _, acc := range s.accounts {
		if acc.OwnerID == ownerID {
			cp := *acc
			result = append(result, &cp)
		}
	}
	return result
}

// GetAccountsByAccessToken retrieves accounts associated with an authorized access token.
func (s *LedgerStore) GetAccountsByAccessToken(accessToken string) ([]*BankAccount, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tok, exists := s.accessTokens[accessToken]
	if !exists {
		return nil, ErrInvalidToken
	}

	var result []*BankAccount
	for _, accID := range tok.AccountIDs {
		if acc, ok := s.accounts[accID]; ok {
			cp := *acc
			result = append(result, &cp)
		}
	}
	return result, nil
}

// CreateLinkToken generates an ephemeral Plaid-style link session token.
func (s *LedgerStore) CreateLinkToken(clientUserID string) *LinkToken {
	s.mu.Lock()
	defer s.mu.Unlock()

	tokID := fmt.Sprintf("link-sandbox-%d", time.Now().UnixNano())
	now := time.Now().UTC()
	tok := &LinkToken{
		LinkToken:    tokID,
		ClientUserID: clientUserID,
		CreatedAt:    now,
		ExpiresAt:    now.Add(4 * time.Hour),
	}
	s.linkTokens[tokID] = tok
	return tok
}

// ExchangePublicToken exchanges a public link token for an access token.
func (s *LedgerStore) ExchangePublicToken(publicToken, clientUserID string) (*AccessToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var matchedAccountIDs []string
	for _, acc := range s.accounts {
		if acc.OwnerID == clientUserID {
			matchedAccountIDs = append(matchedAccountIDs, acc.AccountID)
		}
	}

	tokenID := fmt.Sprintf("access-sandbox-%d", time.Now().UnixNano())
	itemID := fmt.Sprintf("item-sandbox-%d", time.Now().UnixNano())
	tok := &AccessToken{
		AccessToken: tokenID,
		ItemID:      itemID,
		OwnerID:     clientUserID,
		AccountIDs:  matchedAccountIDs,
		CreatedAt:   time.Now().UTC(),
	}
	s.accessTokens[tokenID] = tok
	return tok, nil
}

// CreateTransfer initiates an ACH transfer (debit pull into OCI or credit push to bank account).
func (s *LedgerStore) CreateTransfer(accountID string, amount float64, direction, description string) (*ACHTransfer, error) {
	return s.CreateTransferWithReference(accountID, amount, direction, description, "")
}

// CreateTransferWithReference initiates an ACH transfer idempotently: when a
// non-empty reference is presented and a transfer with the same reference
// already exists, the existing transfer is returned unchanged instead of
// creating a duplicate. This makes redelivered settlement requests safe.
func (s *LedgerStore) CreateTransferWithReference(accountID string, amount float64, direction, description, reference string) (*ACHTransfer, error) {
	transfer, _, err := s.CreateTransferIdempotent(accountID, amount, direction, description, reference)
	return transfer, err
}

// CreateTransferIdempotent behaves like CreateTransferWithReference and
// additionally reports whether the returned transfer was an idempotent
// replay of an earlier accepted request rather than a newly created one.
func (s *LedgerStore) CreateTransferIdempotent(accountID string, amount float64, direction, description, reference string) (*ACHTransfer, bool, error) {
	if amount <= 0 {
		return nil, false, ErrInvalidAmount
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if reference != "" {
		if existing := s.findByReferenceLocked(reference); existing != nil {
			cp := *existing
			return &cp, true, nil
		}
	}

	acc, exists := s.accounts[accountID]
	if !exists {
		return nil, false, ErrAccountNotFound
	}

	custody, cExists := s.accounts[s.custodyAccountID]
	if !cExists {
		return nil, false, ErrCustodyNotFound
	}

	now := time.Now().UTC()
	transferID := fmt.Sprintf("tr_%d", now.UnixNano())

	if direction == "debit" {
		// Pulling funds from customer bank into OCI
		if s.autoReplenish && amount <= acc.seedAvailable && acc.AvailableBalance < amount {
			replenishAvailableToSeed(acc)
		}
		if acc.AvailableBalance < amount {
			// Failed (rejected) transfers do not consume the reference: a
			// later retry with the same reference may still settle.
			failedTransfer := &ACHTransfer{
				TransferID:       transferID,
				AccountID:        accountID,
				Amount:           amount,
				Direction:        direction,
				Type:             "ach",
				Status:           TransferStatusFailed,
				ReturnCode:       "R01",
				Description:      description,
				CreatedAt:        now,
				CustodyAccountID: custody.AccountID,
			}
			s.transfers[transferID] = failedTransfer
			return failedTransfer, false, ErrInsufficientFunds
		}

		// Hold funds from available balance immediately
		acc.AvailableBalance -= amount
		if s.autoReplenish && acc.seedAvailable > 0 && acc.AvailableBalance < acc.seedAvailable/4 {
			// Proactively replenish so downstream pre-authorization checks (GetAccounts)
			// also observe a healthy balance under sustained concurrency, while single
			// debits exceeding seedAvailable (e.g. Chloe's $50,000 NSF check) still reject.
			replenishAvailableToSeed(acc)
		}
	}

	transfer := &ACHTransfer{
		TransferID:       transferID,
		AccountID:        accountID,
		Amount:           amount,
		Direction:        direction,
		Type:             "ach",
		Status:           TransferStatusPending,
		Description:      description,
		Reference:        reference,
		CreatedAt:        now,
		CustodyAccountID: custody.AccountID,
	}
	s.transfers[transferID] = transfer

	cp := *transfer
	return &cp, false, nil
}

// replenishAvailableToSeed restores the account's available balance to its
// seeded baseline and credits the identical delta to the current balance.
// Settlement draws the current balance down for every settled debit, so
// replenishing only the available balance would otherwise drive the current
// balance negative under sustained load even while the available balance stays
// healthy. Callers must hold s.mu.
func replenishAvailableToSeed(acc *BankAccount) {
	delta := acc.seedAvailable - acc.AvailableBalance
	acc.AvailableBalance = acc.seedAvailable
	acc.CurrentBalance += delta
}

// findByReferenceLocked returns the first accepted (non-failed) transfer that
// was created with the given reference. Callers must hold s.mu.
func (s *LedgerStore) findByReferenceLocked(reference string) *ACHTransfer {
	for _, t := range s.transfers {
		if t.Reference == reference && t.Status != TransferStatusFailed {
			return t
		}
	}
	return nil
}

// GetTransfer retrieves a transfer by its unique ID.
func (s *LedgerStore) GetTransfer(transferID string) (*ACHTransfer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	t, exists := s.transfers[transferID]
	if !exists {
		return nil, ErrTransferNotFound
	}
	cp := *t
	return &cp, nil
}

// ListTransfers lists transfers filtered by accountID or returns all if empty.
func (s *LedgerStore) ListTransfers(accountID string) []*ACHTransfer {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []*ACHTransfer
	for _, t := range s.transfers {
		if accountID == "" || t.AccountID == accountID {
			cp := *t
			result = append(result, &cp)
		}
	}
	return result
}

// GetPendingTransfers returns all transfers currently in pending or posted status.
func (s *LedgerStore) GetPendingTransfers() []*ACHTransfer {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []*ACHTransfer
	for _, t := range s.transfers {
		if t.Status == TransferStatusPending || t.Status == TransferStatusPosted {
			cp := *t
			result = append(result, &cp)
		}
	}
	return result
}

// UpdateTransferStatus updates the status and handles clearing balances.
func (s *LedgerStore) UpdateTransferStatus(transferID string, targetStatus ACHTransferStatus, returnCode string) (*ACHTransfer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	transfer, exists := s.transfers[transferID]
	if !exists {
		return nil, ErrTransferNotFound
	}

	acc, accExists := s.accounts[transfer.AccountID]
	if !accExists {
		return nil, ErrAccountNotFound
	}

	custody, cExists := s.accounts[s.custodyAccountID]
	if !cExists {
		return nil, ErrCustodyNotFound
	}

	oldStatus := transfer.Status
	transfer.Status = targetStatus

	now := time.Now().UTC()

	switch targetStatus {
	case TransferStatusSettled:
		transfer.SettledAt = &now
		transfer.ReturnCode = ""
		if transfer.Direction == "debit" {
			// Complete debit: clear CurrentBalance hold
			acc.CurrentBalance -= transfer.Amount
			custody.CurrentBalance += transfer.Amount
			custody.AvailableBalance += transfer.Amount
		} else if transfer.Direction == "credit" {
			// Complete credit to customer
			acc.CurrentBalance += transfer.Amount
			acc.AvailableBalance += transfer.Amount
			custody.CurrentBalance -= transfer.Amount
			custody.AvailableBalance -= transfer.Amount
		}

	case TransferStatusReturned, TransferStatusFailed, TransferStatusCancelled:
		transfer.ReturnCode = returnCode
		// If debit was held in pending/posted state, release the available balance hold
		if transfer.Direction == "debit" && (oldStatus == TransferStatusPending || oldStatus == TransferStatusPosted) {
			acc.AvailableBalance += transfer.Amount
		}
	}

	cp := *transfer
	return &cp, nil
}
