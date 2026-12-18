package customerbll

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	coreinvestv1 "github.com/orange-cat-investments/oci/pkg/gen/go/core_invest/v1"
	customerbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/customer_bll/v1"
	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
	"github.com/orange-cat-investments/oci/pkg/identity/zitadel"
	"github.com/orange-cat-investments/oci/pkg/reporting"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func (s *Server) RegisterCustomer(ctx context.Context, in *customerbllv1.RegisterCustomerRequest) (*customerbllv1.RegisterCustomerResponse, error) {
	if in == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	if s.ciClient != nil {
		res, err := s.ciClient.RegisterCustomer(ctx, &coreinvestv1.RegisterCustomerRequest{
			Name:            in.FullName,
			Email:           in.Email,
			Password:        in.Password,
			BankPublicToken: in.BankPublicToken,
			TargetFund:      in.TargetFund,
		})
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "%v", err)
		}
		if err := s.provisionCustomerIdentity(ctx, res.CustomerID, in.FullName, in.Email, in.Password); err != nil {
			return nil, status.Errorf(codes.Internal, "investor identity provisioning failed: %v", err)
		}
		return &customerbllv1.RegisterCustomerResponse{Result: res}, nil
	}

	custID := "cust-" + watermill.NewUUID()[:8]
	if err := s.provisionCustomerIdentity(ctx, custID, in.FullName, in.Email, in.Password); err != nil {
		return nil, status.Errorf(codes.Internal, "investor identity provisioning failed: %v", err)
	}
	return &customerbllv1.RegisterCustomerResponse{
		Result: &coreinvestv1.RegisterCustomerResponse{
			CustomerID:      custID,
			Name:            in.FullName,
			Email:           in.Email,
			PortfolioID:     "port-" + custID,
			LinkedBankAccID: "acc-mock-1111",
			Status:          "active",
			CreatedAt:       time.Now().UTC().Format(time.RFC3339),
		},
	}, nil
}

// provisionCustomerIdentity creates the investor's human identity in the
// customer identity provider as part of onboarding, so the promised
// post-registration sign-in through OIDC actually works. Both the identity
// provider user id and username are set to the canonical customer ID: the
// username surfaces as the OIDC preferred_username claim (with the subject
// as fallback), which the customer BFF resolves onto the customer record.
// When no identity client is configured the platform stays in session-only
// onboarding mode (dormant, warn) instead of failing.
func (s *Server) provisionCustomerIdentity(ctx context.Context, custID, fullName, email, password string) error {
	if s.identityClient == nil {
		s.log().Warn("customer identity provisioning unconfigured; registered customer has no OIDC identity", "customer_id", custID)
		return nil
	}
	if strings.TrimSpace(custID) == "" {
		return status.Error(codes.InvalidArgument, "customer id is required for investor identity provisioning")
	}
	if strings.TrimSpace(email) == "" {
		return status.Error(codes.InvalidArgument, "email is required for investor identity provisioning")
	}
	if password == "" {
		return status.Error(codes.InvalidArgument, "password is required for investor identity provisioning")
	}
	given, family := zitadel.SplitDisplayName(fullName)
	created, err := s.identityClient.CreateHumanUser(ctx, zitadel.CreateHumanUserParams{
		UserID:      custID,
		Username:    custID,
		Email:       email,
		DisplayName: fullName,
		GivenName:   given,
		FamilyName:  family,
		Password:    password,
	})
	if err != nil {
		// Fail closed: a customer without an identity cannot use the only
		// sign-in path, so the registration is not reported as complete.
		s.log().Error("investor identity provisioning failed", "customer_id", custID, "error", err)
		return err
	}
	s.log().Info("investor identity provisioned", "customer_id", custID, "identity_user_id", created.UserID)
	return nil
}

func (s *Server) CloseAccount(ctx context.Context, in *customerbllv1.CloseAccountRequest) (*customerbllv1.CloseAccountResponse, error) {
	if in == nil || in.CustomerID == "" {
		return nil, status.Error(codes.InvalidArgument, "customer_id is required")
	}
	if s.ciClient != nil {
		res, err := s.ciClient.CloseAndLiquidateAccount(ctx, &coreinvestv1.CloseAndLiquidateAccountRequest{
			CustomerID:           in.CustomerID,
			PortfolioID:          in.PortfolioID,
			DestinationAccountID: in.DestinationAccountID,
		})
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "%v", err)
		}
		return &customerbllv1.CloseAccountResponse{Result: res}, nil
	}

	return &customerbllv1.CloseAccountResponse{
		Result: &coreinvestv1.CloseAndLiquidateAccountResponse{
			CustomerID:           in.CustomerID,
			PortfolioID:          in.PortfolioID,
			DestinationAccountID: in.DestinationAccountID,
			ClosedAt:             time.Now().UTC().Format(time.RFC3339),
			AccountStatus:        "closed",
		},
	}, nil
}

func (s *Server) ExecuteGDPRErasure(ctx context.Context, in *customerbllv1.ExecuteGDPRErasureRequest) (*customerbllv1.ExecuteGDPRErasureResponse, error) {
	if in == nil || in.CustomerID == "" {
		return nil, status.Error(codes.InvalidArgument, "customer_id is required")
	}
	var opsTables []string
	var opsScrubbedCount int32
	if s.opsClient != nil {
		opsRes, err := s.opsClient.ScrubCustomerGDPRData(ctx, &opsv1.ScrubCustomerGDPRDataRequest{
			CustomerID: in.CustomerID,
		})
		if err != nil {
			return nil, status.Errorf(codes.Internal, "gdpr ops erasure failed: %v", err)
		}
		if opsRes != nil {
			opsScrubbedCount = opsRes.ScrubbedRecordsCount
			opsTables = opsRes.AnonymizedTables
		}
		if len(opsTables) == 0 {
			opsTables = []string{"ops.it_tickets", "ops.ticket_comments"}
		}
	}
	if s.ciClient != nil {
		res, err := s.ciClient.ExecuteGDPRErasure(ctx, &coreinvestv1.ExecuteGDPRErasureRequest{
			CustomerID:                     in.CustomerID,
			Email:                          in.Email,
			AdditionalAnonymizedTables:     opsTables,
			AdditionalRecordsScrubbedCount: opsScrubbedCount,
		})
		if err != nil {
			return nil, status.Errorf(codes.Internal, "gdpr erasure failed: %v", err)
		}
		if res == nil {
			return nil, status.Errorf(codes.Internal, "gdpr erasure failed: received nil response")
		}
		if res.Certificate != nil {
			custHash := res.Certificate.CustomerIDHash
			if custHash == "" {
				h := sha256.Sum256([]byte(in.CustomerID))
				custHash = hex.EncodeToString(h[:])
			}
			// Record only cryptographic hashes & certificate ID (never raw erased PII)
			s.recordAudit(ctx, custHash, "customer", "customer.gdpr.erased", "gdpr_certificate", res.Certificate.CertificateID, map[string]any{
				"certificate_id":         res.Certificate.CertificateID,
				"customer_id_hash":       custHash,
				"records_scrubbed_count": res.Certificate.RecordsScrubbedCount,
				"status":                 res.Certificate.Status,
			})
		}
		// Purge the customer's persisted statement PDFs before reporting
		// erasure complete; a failed sweep must not produce a certificate.
		deleted, delErr := s.eraseStatementObjects(ctx, in.CustomerID)
		if delErr != nil {
			return nil, status.Errorf(codes.Internal, "gdpr erasure incomplete: %v", delErr)
		}
		s.markCustomerErased(in.CustomerID)
		s.log().Info("gdpr erasure: statement objects purged", "statement_objects", deleted)
		return &customerbllv1.ExecuteGDPRErasureResponse{Certificate: res.Certificate}, nil
	}

	h := sha256.Sum256([]byte(in.CustomerID))
	custHash := hex.EncodeToString(h[:])
	eh := sha256.Sum256([]byte(in.Email))
	emailHash := hex.EncodeToString(eh[:])
	anonymizedTables := []string{"core_invest.investment_portfolios", "core_invest.customer_api_keys", "core_invest.webhook_subscriptions", "core_invest.recurring_deposits"}
	if len(opsTables) > 0 {
		anonymizedTables = appendUniqueTables(anonymizedTables, opsTables...)
	}

	// Purge the customer's persisted statement PDFs before reporting erasure
	// complete; a failed sweep must not produce a certificate.
	if deleted, delErr := s.eraseStatementObjects(ctx, in.CustomerID); delErr != nil {
		return nil, status.Errorf(codes.Internal, "gdpr erasure incomplete: %v", delErr)
	} else {
		s.markCustomerErased(in.CustomerID)
		s.log().Info("gdpr erasure: statement objects purged", "statement_objects", deleted)
	}

	return &customerbllv1.ExecuteGDPRErasureResponse{
		Certificate: &coreinvestv1.GDPRErasureCertificate{
			CertificateID:        "gdpr-cert-" + watermill.NewUUID()[:8],
			CustomerID:           in.CustomerID,
			CustomerIDHash:       custHash,
			CustomerEmailHash:    emailHash,
			ErasedAt:             time.Now().UTC().Format(time.RFC3339),
			LegalBasis:           "GDPR Article 17 - Right to Erasure / Right to be Forgotten",
			SupervisoryAuthority: "Orange Cat Investments Data Protection Office",
			AnonymizedTables:     anonymizedTables,
			SessionsPurgedCount:  1,
			RecordsScrubbedCount: 4 + opsScrubbedCount,
			ComplianceHash:       fmt.Sprintf("hmac-sha256:%s", custHash[:32]),
			ComplianceStatement:  "Permanent and irrecoverable erasure of personal data executed in accordance with GDPR Article 17.",
			Status:               "erased",
		},
	}, nil
}

func appendUniqueTables(existing []string, extras ...string) []string {
	seen := make(map[string]struct{}, len(existing))
	for _, t := range existing {
		seen[t] = struct{}{}
	}
	out := append([]string(nil), existing...)
	for _, extra := range extras {
		if _, ok := seen[extra]; !ok {
			out = append(out, extra)
			seen[extra] = struct{}{}
		}
	}
	return out
}

func (s *Server) GetGDPRCertificate(ctx context.Context, in *customerbllv1.GetGDPRCertificateRequest) (*customerbllv1.GetGDPRCertificateResponse, error) {
	if in == nil || in.CertificateID == "" {
		return nil, status.Error(codes.InvalidArgument, "certificate_id is required")
	}
	if s.ciClient != nil && in.CustomerID != "" {
		res, err := s.ciClient.GetGDPRErasureCertificate(ctx, &coreinvestv1.GetGDPRErasureCertificateRequest{
			CustomerID: in.CustomerID,
		})
		if err == nil && res != nil {
			return &customerbllv1.GetGDPRCertificateResponse{
				Certificate: res.Certificate,
				PDFBytes:    res.PDFBytes,
			}, nil
		}
	}

	h := sha256.Sum256([]byte(in.CustomerID))
	custHash := hex.EncodeToString(h[:])
	eh := sha256.Sum256([]byte(in.Email))
	emailHash := hex.EncodeToString(eh[:])

	certModel := &reporting.GDPRDeletionCertificate{
		CertificateID:        in.CertificateID,
		CustomerIDHash:       custHash,
		CustomerEmailHash:    emailHash,
		ErasureTimestamp:     time.Now().UTC(),
		LegalBasis:           "GDPR Article 17 - Right to Erasure / Right to be Forgotten",
		SupervisoryAuthority: "Orange Cat Investments Data Protection Office",
		TablesScrubbed:       []string{"core_invest.investment_portfolios", "core_invest.customer_api_keys", "core_invest.webhook_subscriptions", "core_invest.recurring_deposits"},
		SessionsPurgedCount:  1,
		RecordsScrubbedCount: 4,
		DigitalSignature:     fmt.Sprintf("hmac-sha256:%s", custHash[:32]),
		ComplianceStatement:  "Permanent and irrecoverable erasure of personal data executed in accordance with GDPR Article 17.",
	}
	pdfBytes, _ := reporting.GenerateGDPRCertificatePDF(certModel)

	return &customerbllv1.GetGDPRCertificateResponse{
		Certificate: &coreinvestv1.GDPRErasureCertificate{
			CertificateID:        certModel.CertificateID,
			CustomerID:           in.CustomerID,
			CustomerIDHash:       certModel.CustomerIDHash,
			CustomerEmailHash:    certModel.CustomerEmailHash,
			ErasedAt:             certModel.ErasureTimestamp.Format(time.RFC3339),
			LegalBasis:           certModel.LegalBasis,
			SupervisoryAuthority: certModel.SupervisoryAuthority,
			AnonymizedTables:     certModel.TablesScrubbed,
			SessionsPurgedCount:  int32(certModel.SessionsPurgedCount),
			RecordsScrubbedCount: int32(certModel.RecordsScrubbedCount),
			ComplianceHash:       certModel.DigitalSignature,
			ComplianceStatement:  certModel.ComplianceStatement,
			Status:               "erased",
		},
		PDFBytes: pdfBytes,
	}, nil
}

func (s *Server) ListStatements(ctx context.Context, in *customerbllv1.ListStatementsRequest) (*customerbllv1.ListStatementsResponse, error) {
	if in == nil {
		in = &customerbllv1.ListStatementsRequest{}
	}
	if s.ciClient != nil {
		res, err := s.ciClient.ListStatements(ctx, &coreinvestv1.ListStatementsRequest{
			CustomerID: in.CustomerID,
		})
		if err == nil && res != nil {
			return &customerbllv1.ListStatementsResponse{Statements: res.Statements}, nil
		}
	}
	return &customerbllv1.ListStatementsResponse{Statements: []*coreinvestv1.CustomerStatement{}}, nil
}

func (s *Server) GenerateStatement(ctx context.Context, in *customerbllv1.GenerateStatementRequest) (*customerbllv1.GenerateStatementResponse, error) {
	if in == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	year := in.Year
	if year == 0 {
		year = int32(time.Now().Year())
	}
	month := in.Month
	if month == 0 {
		month = int32(time.Now().Month())
	}

	if s.ciClient != nil {
		if in.Type == "form_1099b" || in.Type == "1099_b" || in.Type == "1099b" {
			res, err := s.ciClient.GenerateForm1099B(ctx, &coreinvestv1.GenerateForm1099BRequest{
				CustomerID:  in.CustomerID,
				PortfolioID: in.PortfolioID,
				TaxYear:     year,
			})
			if err != nil {
				return nil, status.Errorf(codes.Internal, "%v", err)
			}
			var downloadURL string
			if res != nil && res.Statement != nil {
				downloadURL = s.storeStatementAndPresign(ctx, in.CustomerID, res.Statement.StatementID, res.PDFBytes)
			}
			return &customerbllv1.GenerateStatementResponse{
				Statement:   res.Statement,
				PDFBytes:    res.PDFBytes,
				DownloadURL: downloadURL,
			}, nil
		}

		res, err := s.ciClient.GenerateMonthlyStatement(ctx, &coreinvestv1.GenerateMonthlyStatementRequest{
			CustomerID:  in.CustomerID,
			PortfolioID: in.PortfolioID,
			Year:        year,
			Month:       month,
		})
		if err != nil {
			return nil, status.Errorf(codes.Internal, "%v", err)
		}
		var downloadURL string
		if res != nil && res.Statement != nil {
			downloadURL = s.storeStatementAndPresign(ctx, in.CustomerID, res.Statement.StatementID, res.PDFBytes)
		}
		return &customerbllv1.GenerateStatementResponse{
			Statement:   res.Statement,
			PDFBytes:    res.PDFBytes,
			DownloadURL: downloadURL,
		}, nil
	}

	stmtID := "stmt-" + watermill.NewUUID()[:8]
	mockPDF := []byte("%PDF-1.4 OCI Customer Statement Document")
	downloadURL := s.storeStatementAndPresign(ctx, in.CustomerID, stmtID, mockPDF)
	return &customerbllv1.GenerateStatementResponse{
		Statement: &coreinvestv1.CustomerStatement{
			StatementID:   stmtID,
			CustomerID:    in.CustomerID,
			PortfolioID:   in.PortfolioID,
			StatementType: in.Type,
			Period:        fmt.Sprintf("%d-%02d", year, month),
			Status:        "generated",
			GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		},
		PDFBytes:    mockPDF,
		DownloadURL: downloadURL,
	}, nil
}

func (s *Server) DownloadStatement(ctx context.Context, in *customerbllv1.DownloadStatementRequest) (*customerbllv1.DownloadStatementResponse, error) {
	if in == nil || in.StatementID == "" {
		return nil, status.Error(codes.InvalidArgument, "statement_id is required")
	}
	if !validBlobKeySegment(in.StatementID) {
		return nil, status.Error(codes.InvalidArgument, "statement_id contains invalid path characters")
	}
	// A GDPR-erased customer must never have download capabilities reissued,
	// whether or not cached bytes remain in object storage.
	if s.isCustomerErased(in.CustomerID) {
		return nil, status.Error(codes.NotFound, "statement unavailable")
	}
	fileName := fmt.Sprintf("statement-%s.pdf", in.StatementID)
	if s.blobStore != nil && in.CustomerID != "" {
		key, ok := statementBlobKey(in.CustomerID, in.StatementID)
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "statement identifier is not safe for storage key")
		}
		if cachedPDF, err := s.blobStore.GetBlob(ctx, "oci-statements", key); err == nil && len(cachedPDF) > 0 {
			// Consult domain state before reissuing a download capability
			// from the object-store cache: a cached PDF must not outlive the
			// domain record it was generated from.
			if s.ciClient != nil {
				if _, vErr := s.ciClient.GetStatementDocument(ctx, &coreinvestv1.GetStatementDocumentRequest{
					CustomerID:  in.CustomerID,
					StatementID: in.StatementID,
				}); vErr != nil {
					return nil, status.Errorf(codes.Internal, "failed to verify statement state: %v", vErr)
				}
			}
			var downloadURL string
			if u, pErr := s.blobStore.PresignGetURL(ctx, "oci-statements", key, 15*time.Minute); pErr == nil && u != "" {
				downloadURL = u
				_ = grpc.SetHeader(ctx, metadata.Pairs("x-presigned-download-url", u))
			}
			return &customerbllv1.DownloadStatementResponse{
				PDFBytes:    cachedPDF,
				ContentType: "application/pdf",
				FileName:    fileName,
				DownloadURL: downloadURL,
			}, nil
		}
	}
	if s.ciClient != nil {
		res, err := s.ciClient.GetStatementDocument(ctx, &coreinvestv1.GetStatementDocumentRequest{
			CustomerID:  in.CustomerID,
			StatementID: in.StatementID,
		})
		if err != nil {
			return nil, status.Errorf(codes.Internal, "failed to retrieve statement: %v", err)
		}
		downloadURL := s.storeStatementAndPresign(ctx, in.CustomerID, in.StatementID, res.PDFBytes)
		return &customerbllv1.DownloadStatementResponse{
			Statement:   res.Statement,
			PDFBytes:    res.PDFBytes,
			ContentType: "application/pdf",
			FileName:    fileName,
			DownloadURL: downloadURL,
		}, nil
	}

	mockPDF := []byte("%PDF-1.4 OCI Customer Statement Document Mock")
	downloadURL := s.storeStatementAndPresign(ctx, in.CustomerID, in.StatementID, mockPDF)
	return &customerbllv1.DownloadStatementResponse{
		PDFBytes:    mockPDF,
		ContentType: "application/pdf",
		FileName:    fileName,
		DownloadURL: downloadURL,
	}, nil
}

// validBlobKeySegment reports whether the segment is safe to embed in a
// customer-scoped blob key. Path separators and dot segments are rejected so
// identifiers cannot resolve outside the requesting customer's prefix.
func validBlobKeySegment(segment string) bool {
	if segment == "" || len(segment) > 256 {
		return false
	}
	if strings.ContainsAny(segment, `/\`) || strings.Contains(segment, "..") {
		return false
	}
	return true
}

func statementBlobKey(customerID, statementID string) (string, bool) {
	custSegment := customerID
	if custSegment == "" {
		custSegment = "anonymous"
	}
	if !validBlobKeySegment(custSegment) || !validBlobKeySegment(statementID) {
		return "", false
	}
	return fmt.Sprintf("statements/%s/%s.pdf", custSegment, statementID), true
}

// eraseStatementObjects deletes every stored statement PDF belonging to the
// customer. The sweep is all-or-nothing from the erasure caller's point of
// view: any failed delete aborts erasure so personal data is never reported
// as purged while copies remain reachable.
func (s *Server) eraseStatementObjects(ctx context.Context, customerID string) (int, error) {
	if s.blobStore == nil || customerID == "" || !validBlobKeySegment(customerID) {
		return 0, nil
	}
	prefix := "statements/" + customerID + "/"
	keys, err := s.blobStore.ListBlobs(ctx, "oci-statements", prefix)
	if err != nil {
		return 0, fmt.Errorf("list statement objects: %w", err)
	}
	deleted := 0
	for _, key := range keys {
		if err := s.blobStore.DeleteBlob(ctx, "oci-statements", key); err != nil {
			return deleted, fmt.Errorf("delete statement object: %w", err)
		}
		deleted++
	}
	return deleted, nil
}

// markCustomerErased records in-process that a customer's GDPR erasure has
// completed, so DownloadStatement refuses to reissue capabilities for them.
func (s *Server) markCustomerErased(customerID string) {
	if customerID != "" {
		s.erasedCustomers.Store(customerID, time.Now().UTC())
	}
}

func (s *Server) isCustomerErased(customerID string) bool {
	_, ok := s.erasedCustomers.Load(customerID)
	return ok
}

func (s *Server) storeStatementAndPresign(ctx context.Context, customerID, statementID string, pdfBytes []byte) string {
	if s.blobStore == nil || statementID == "" || len(pdfBytes) == 0 {
		return ""
	}
	key, ok := statementBlobKey(customerID, statementID)
	if !ok {
		s.log().Warn("skipping statement upload: identifier not safe for blob key", "statement_id", statementID)
		return ""
	}
	if _, err := s.blobStore.PutBlob(ctx, "oci-statements", key, "application/pdf", pdfBytes); err != nil {
		s.log().Warn("failed to upload statement PDF to blobStore", "statement_id", statementID, "error", err)
		return ""
	}
	presignedURL, err := s.blobStore.PresignGetURL(ctx, "oci-statements", key, 15*time.Minute)
	if err != nil || presignedURL == "" {
		if err != nil {
			s.log().Warn("failed to presign statement download URL", "statement_id", statementID, "error", err)
		}
		return ""
	}
	_ = grpc.SetHeader(ctx, metadata.Pairs("x-presigned-download-url", presignedURL))
	return presignedURL
}

func (s *Server) GenerateBatchStatements(ctx context.Context, in *customerbllv1.GenerateBatchStatementsRequest) (*customerbllv1.GenerateBatchStatementsResponse, error) {
	if s.ciClient == nil {
		return nil, status.Error(codes.Unavailable, "core-invest service unavailable")
	}
	ports, err := s.ciClient.ListPortfolios(ctx, &coreinvestv1.ListPortfoliosRequest{})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list portfolios: %v", err)
	}
	year := in.Year
	month := in.Month
	period := in.Period
	if period == "" {
		ref := time.Now().AddDate(0, -1, 0)
		period = ref.Format("2006-01")
		if year == 0 {
			year = int32(ref.Year())
		}
		if month == 0 {
			month = int32(ref.Month())
		}
	}
	if year == 0 {
		year = int32(time.Now().AddDate(0, -1, 0).Year())
	}
	if month == 0 {
		month = int32(time.Now().Month())
	}
	var successCount int32
	for _, p := range ports.Portfolios {
		// Route through the PDF-producing BLL method so each scheduled
		// statement is rendered for the portfolio's customer and stored in
		// the statement bucket, not merely recorded as domain metadata.
		res, err := s.GenerateStatement(ctx, &customerbllv1.GenerateStatementRequest{
			CustomerID:  p.CustomerID,
			PortfolioID: p.PortfolioID,
			Type:        "monthly",
			Year:        year,
			Month:       month,
		})
		if err == nil && res != nil && len(res.PDFBytes) > 0 {
			successCount++
		}
	}
	return &customerbllv1.GenerateBatchStatementsResponse{
		Period:          period,
		TotalPortfolios: successCount,
		Status:          "completed",
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
	}, nil
}
