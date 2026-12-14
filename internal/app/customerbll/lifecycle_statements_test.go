package customerbll

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	blobstoreS3 "github.com/orange-cat-investments/oci/pkg/blobstore/s3"
	coreinvestv1 "github.com/orange-cat-investments/oci/pkg/gen/go/core_invest/v1"
	customerbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/customer_bll/v1"
	"github.com/orange-cat-investments/oci/pkg/identity/zitadel"
	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestListStatements_Success(t *testing.T) {
	expectedStatements := []*coreinvestv1.CustomerStatement{
		{
			StatementID:   "stmt-101",
			CustomerID:    "cust-123",
			PortfolioID:   "port-123",
			StatementType: "monthly",
			Period:        "2026-01",
			Status:        "generated",
		},
		{
			StatementID:   "stmt-102",
			CustomerID:    "cust-123",
			PortfolioID:   "port-123",
			StatementType: "monthly",
			Period:        "2026-02",
			Status:        "generated",
		},
	}

	mockCI := &mockCoreInvestClient{
		listStatementsFunc: func(ctx context.Context, in *coreinvestv1.ListStatementsRequest) (*coreinvestv1.ListStatementsResponse, error) {
			assert.Equal(t, "cust-123", in.CustomerID)
			return &coreinvestv1.ListStatementsResponse{
				Statements: expectedStatements,
			}, nil
		},
	}

	server := NewServer(Config{})
	server.SetCoreInvestClient(mockCI)

	res, err := server.ListStatements(t.Context(), &customerbllv1.ListStatementsRequest{
		CustomerID: "cust-123",
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Len(t, res.Statements, 2)
	assert.Equal(t, "stmt-101", res.Statements[0].StatementID)
	assert.Equal(t, "stmt-102", res.Statements[1].StatementID)
}

func TestListStatements_CoreInvestErrorFallback(t *testing.T) {
	mockCI := &mockCoreInvestClient{
		listStatementsFunc: func(ctx context.Context, in *coreinvestv1.ListStatementsRequest) (*coreinvestv1.ListStatementsResponse, error) {
			return nil, errors.New("database connection failed")
		},
	}

	server := NewServer(Config{})
	server.SetCoreInvestClient(mockCI)

	res, err := server.ListStatements(t.Context(), &customerbllv1.ListStatementsRequest{
		CustomerID: "cust-123",
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Empty(t, res.Statements)
}

func TestListStatements_NilResponseFromCoreInvest(t *testing.T) {
	mockCI := &mockCoreInvestClient{
		listStatementsFunc: func(ctx context.Context, in *coreinvestv1.ListStatementsRequest) (*coreinvestv1.ListStatementsResponse, error) {
			return nil, nil
		},
	}

	server := NewServer(Config{})
	server.SetCoreInvestClient(mockCI)

	res, err := server.ListStatements(t.Context(), &customerbllv1.ListStatementsRequest{
		CustomerID: "cust-123",
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Empty(t, res.Statements)
}

func TestListStatements_NilCoreInvestClient(t *testing.T) {
	server := NewServer(Config{})

	res, err := server.ListStatements(t.Context(), &customerbllv1.ListStatementsRequest{
		CustomerID: "cust-123",
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Empty(t, res.Statements)
}

func TestListStatements_NilRequest(t *testing.T) {
	server := NewServer(Config{})

	res, err := server.ListStatements(t.Context(), nil)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Empty(t, res.Statements)
}

type mockGDPRCoreInvestClient struct {
	coreinvestv1.CoreInvestServiceClient
	executeGDPRErasureFunc func(ctx context.Context, in *coreinvestv1.ExecuteGDPRErasureRequest) (*coreinvestv1.ExecuteGDPRErasureResponse, error)
}

type mockGDPROpsClient struct {
	opsv1.OpsServiceClient
	scrubGDPRFunc func(ctx context.Context, in *opsv1.ScrubCustomerGDPRDataRequest) (*opsv1.ScrubCustomerGDPRDataResponse, error)
}

func (m *mockGDPROpsClient) ScrubCustomerGDPRData(ctx context.Context, in *opsv1.ScrubCustomerGDPRDataRequest) (*opsv1.ScrubCustomerGDPRDataResponse, error) {
	if m.scrubGDPRFunc != nil {
		return m.scrubGDPRFunc(ctx, in)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockGDPROpsClient) AppendAuditLog(ctx context.Context, in *opsv1.AppendAuditLogRequest) (*opsv1.AppendAuditLogResponse, error) {
	return &opsv1.AppendAuditLogResponse{
		Record: &opsv1.AuditLogRecord{
			ID:      1,
			ActorID: in.ActorID,
			Action:  in.Action,
		},
	}, nil
}

func (m *mockGDPRCoreInvestClient) ExecuteGDPRErasure(ctx context.Context, in *coreinvestv1.ExecuteGDPRErasureRequest) (*coreinvestv1.ExecuteGDPRErasureResponse, error) {
	if m.executeGDPRErasureFunc != nil {
		return m.executeGDPRErasureFunc(ctx, in)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func TestExecuteGDPRErasure(t *testing.T) {
	t.Run("nil request", func(t *testing.T) {
		s := NewServer(Config{})
		resp, err := s.ExecuteGDPRErasure(context.Background(), nil)
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		assert.Equal(t, codes.InvalidArgument, st.Code())
		assert.Nil(t, resp)
	})

	t.Run("empty customer_id", func(t *testing.T) {
		s := NewServer(Config{})
		resp, err := s.ExecuteGDPRErasure(context.Background(), &customerbllv1.ExecuteGDPRErasureRequest{
			CustomerID: "",
			Email:      "user@example.com",
		})
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		assert.Equal(t, codes.InvalidArgument, st.Code())
		assert.Nil(t, resp)
	})

	t.Run("fallback mode without ciClient", func(t *testing.T) {
		s := NewServer(Config{})
		req := &customerbllv1.ExecuteGDPRErasureRequest{
			CustomerID: "cust-12345",
			Email:      "test@example.com",
		}
		resp, err := s.ExecuteGDPRErasure(context.Background(), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.NotNil(t, resp.Certificate)

		cert := resp.Certificate
		assert.Equal(t, "cust-12345", cert.CustomerID)
		assert.True(t, strings.HasPrefix(cert.CertificateID, "gdpr-cert-"))
		assert.Equal(t, 18, len(cert.CertificateID))

		h := sha256.Sum256([]byte("cust-12345"))
		expectedCustHash := hex.EncodeToString(h[:])
		eh := sha256.Sum256([]byte("test@example.com"))
		expectedEmailHash := hex.EncodeToString(eh[:])
		expectedComplianceHash := fmt.Sprintf("hmac-sha256:%s", expectedCustHash[:32])

		assert.Equal(t, expectedCustHash, cert.CustomerIDHash)
		assert.Equal(t, expectedEmailHash, cert.CustomerEmailHash)
		assert.Equal(t, expectedComplianceHash, cert.ComplianceHash)
		assert.Equal(t, "Permanent and irrecoverable erasure of personal data executed in accordance with GDPR Article 17.", cert.ComplianceStatement)

		assert.NotEmpty(t, cert.ErasedAt)
		_, err = time.Parse(time.RFC3339, cert.ErasedAt)
		assert.NoError(t, err)

		assert.Equal(t, "erased", cert.Status)
		assert.Equal(t, "GDPR Article 17 - Right to Erasure / Right to be Forgotten", cert.LegalBasis)
		assert.Equal(t, "Orange Cat Investments Data Protection Office", cert.SupervisoryAuthority)
		assert.Equal(t, []string{"core_invest.investment_portfolios", "core_invest.customer_api_keys", "core_invest.webhook_subscriptions", "core_invest.recurring_deposits"}, cert.AnonymizedTables)
		assert.Equal(t, int32(1), cert.SessionsPurgedCount)
		assert.Equal(t, int32(4), cert.RecordsScrubbedCount)
	})

	t.Run("integrated mode with ciClient success", func(t *testing.T) {
		mockCI := &mockGDPRCoreInvestClient{
			executeGDPRErasureFunc: func(ctx context.Context, in *coreinvestv1.ExecuteGDPRErasureRequest) (*coreinvestv1.ExecuteGDPRErasureResponse, error) {
				assert.Equal(t, "cust-777", in.CustomerID)
				assert.Equal(t, "alice@example.com", in.Email)
				return &coreinvestv1.ExecuteGDPRErasureResponse{
					Certificate: &coreinvestv1.GDPRErasureCertificate{
						CertificateID:        "cert-ci-001",
						CustomerID:           in.CustomerID,
						CustomerIDHash:       "hash-123",
						CustomerEmailHash:    "email-hash-123",
						ErasedAt:             "2026-05-01T12:00:00Z",
						LegalBasis:           "GDPR Article 17",
						SupervisoryAuthority: "OCI DPO",
						AnonymizedTables:     []string{"t1"},
						SessionsPurgedCount:  5,
						RecordsScrubbedCount: 10,
						ComplianceHash:       "comp-hash",
						ComplianceStatement:  "done",
						Status:               "erased",
					},
				}, nil
			},
		}

		s := NewServer(Config{})
		s.SetCoreInvestClient(mockCI)

		resp, err := s.ExecuteGDPRErasure(context.Background(), &customerbllv1.ExecuteGDPRErasureRequest{
			CustomerID: "cust-777",
			Email:      "alice@example.com",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.NotNil(t, resp.Certificate)
		assert.Equal(t, "cert-ci-001", resp.Certificate.CertificateID)
		assert.Equal(t, "cust-777", resp.Certificate.CustomerID)
		assert.Equal(t, "hash-123", resp.Certificate.CustomerIDHash)
		assert.Equal(t, "email-hash-123", resp.Certificate.CustomerEmailHash)
		assert.Equal(t, "2026-05-01T12:00:00Z", resp.Certificate.ErasedAt)
		assert.Equal(t, "GDPR Article 17", resp.Certificate.LegalBasis)
		assert.Equal(t, "OCI DPO", resp.Certificate.SupervisoryAuthority)
		assert.Equal(t, []string{"t1"}, resp.Certificate.AnonymizedTables)
		assert.Equal(t, int32(5), resp.Certificate.SessionsPurgedCount)
		assert.Equal(t, int32(10), resp.Certificate.RecordsScrubbedCount)
		assert.Equal(t, "comp-hash", resp.Certificate.ComplianceHash)
		assert.Equal(t, "done", resp.Certificate.ComplianceStatement)
		assert.Equal(t, "erased", resp.Certificate.Status)
	})

	t.Run("integrated mode with ciClient error propagation", func(t *testing.T) {
		mockCI := &mockGDPRCoreInvestClient{
			executeGDPRErasureFunc: func(ctx context.Context, in *coreinvestv1.ExecuteGDPRErasureRequest) (*coreinvestv1.ExecuteGDPRErasureResponse, error) {
				return nil, errors.New("database connection failed")
			},
		}

		s := NewServer(Config{})
		s.SetCoreInvestClient(mockCI)

		resp, err := s.ExecuteGDPRErasure(context.Background(), &customerbllv1.ExecuteGDPRErasureRequest{
			CustomerID: "cust-err",
			Email:      "err@example.com",
		})
		require.Error(t, err)
		assert.Nil(t, resp)
		st, ok := status.FromError(err)
		require.True(t, ok)
		assert.Equal(t, codes.Internal, st.Code())
		assert.Contains(t, st.Message(), "gdpr erasure failed")
	})

	t.Run("integrated mode with ciClient nil response", func(t *testing.T) {
		mockCI := &mockGDPRCoreInvestClient{
			executeGDPRErasureFunc: func(ctx context.Context, in *coreinvestv1.ExecuteGDPRErasureRequest) (*coreinvestv1.ExecuteGDPRErasureResponse, error) {
				return nil, nil // No error but nil response
			},
		}

		s := NewServer(Config{})
		s.SetCoreInvestClient(mockCI)

		resp, err := s.ExecuteGDPRErasure(context.Background(), &customerbllv1.ExecuteGDPRErasureRequest{
			CustomerID: "cust-nil",
			Email:      "nil@example.com",
		})
		require.Error(t, err)
		assert.Nil(t, resp)
		st, ok := status.FromError(err)
		require.True(t, ok)
		assert.Equal(t, codes.Internal, st.Code())
		assert.Contains(t, st.Message(), "received nil response")
	})

	t.Run("integrated mode orchestrates opsClient GDPR erasure and passes ops scope to core-invest", func(t *testing.T) {
		opsCalled := false
		mockOps := &mockGDPROpsClient{
			scrubGDPRFunc: func(ctx context.Context, in *opsv1.ScrubCustomerGDPRDataRequest) (*opsv1.ScrubCustomerGDPRDataResponse, error) {
				opsCalled = true
				assert.Equal(t, "cust-777", in.CustomerID)
				return &opsv1.ScrubCustomerGDPRDataResponse{
					CustomerID:           in.CustomerID,
					ScrubbedRecordsCount: 3,
					AnonymizedTables:     []string{"ops.it_tickets", "ops.ticket_comments"},
				}, nil
			},
		}
		mockCI := &mockGDPRCoreInvestClient{
			executeGDPRErasureFunc: func(ctx context.Context, in *coreinvestv1.ExecuteGDPRErasureRequest) (*coreinvestv1.ExecuteGDPRErasureResponse, error) {
				assert.Equal(t, []string{"ops.it_tickets", "ops.ticket_comments"}, in.AdditionalAnonymizedTables)
				assert.Equal(t, int32(3), in.AdditionalRecordsScrubbedCount)
				return &coreinvestv1.ExecuteGDPRErasureResponse{
					Certificate: &coreinvestv1.GDPRErasureCertificate{
						CertificateID:        "cert-ci-ops-001",
						CustomerID:           in.CustomerID,
						AnonymizedTables:     append([]string{"core_invest.investment_portfolios"}, in.AdditionalAnonymizedTables...),
						RecordsScrubbedCount: 2 + in.AdditionalRecordsScrubbedCount,
						Status:               "erased",
					},
				}, nil
			},
		}

		s := NewServer(Config{})
		s.SetCoreInvestClient(mockCI)
		s.SetOpsClient(mockOps)

		resp, err := s.ExecuteGDPRErasure(context.Background(), &customerbllv1.ExecuteGDPRErasureRequest{
			CustomerID: "cust-777",
			Email:      "alice@example.com",
		})
		require.NoError(t, err)
		assert.True(t, opsCalled)
		assert.Equal(t, []string{"core_invest.investment_portfolios", "ops.it_tickets", "ops.ticket_comments"}, resp.Certificate.AnonymizedTables)
		assert.Equal(t, int32(5), resp.Certificate.RecordsScrubbedCount)
	})

	t.Run("opsClient GDPR erasure failure aborts erasure before reporting complete", func(t *testing.T) {
		ciCalled := false
		mockOps := &mockGDPROpsClient{
			scrubGDPRFunc: func(ctx context.Context, in *opsv1.ScrubCustomerGDPRDataRequest) (*opsv1.ScrubCustomerGDPRDataResponse, error) {
				return nil, status.Error(codes.Unavailable, "ops-api down")
			},
		}
		mockCI := &mockGDPRCoreInvestClient{
			executeGDPRErasureFunc: func(ctx context.Context, in *coreinvestv1.ExecuteGDPRErasureRequest) (*coreinvestv1.ExecuteGDPRErasureResponse, error) {
				ciCalled = true
				return &coreinvestv1.ExecuteGDPRErasureResponse{}, nil
			},
		}

		s := NewServer(Config{})
		s.SetCoreInvestClient(mockCI)
		s.SetOpsClient(mockOps)

		resp, err := s.ExecuteGDPRErasure(context.Background(), &customerbllv1.ExecuteGDPRErasureRequest{
			CustomerID: "cust-777",
			Email:      "alice@example.com",
		})
		require.Error(t, err)
		assert.Nil(t, resp)
		assert.False(t, ciCalled)
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Contains(t, err.Error(), "gdpr ops erasure failed")
	})
}

func TestDownloadStatement_ValidationErrors(t *testing.T) {
	srv := NewServer(Config{})
	ctx := context.Background()

	// 1. Nil request
	res, err := srv.DownloadStatement(ctx, nil)
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Contains(t, err.Error(), "statement_id is required")

	// 2. Empty statement_id
	res, err = srv.DownloadStatement(ctx, &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-123",
		StatementID: "",
	})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Contains(t, err.Error(), "statement_id is required")
}

func TestDownloadStatement_MockFallback(t *testing.T) {
	srv := NewServer(Config{})
	ctx := context.Background()

	res, err := srv.DownloadStatement(ctx, &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-123",
		StatementID: "stmt-mock-99",
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "application/pdf", res.ContentType)
	assert.Equal(t, "statement-stmt-mock-99.pdf", res.FileName)
	assert.Equal(t, []byte("%PDF-1.4 OCI Customer Statement Document Mock"), res.PDFBytes)
	assert.Nil(t, res.Statement)
}

func TestDownloadStatement_CoreInvestSuccess(t *testing.T) {
	mockCI := &mockCoreInvestClient{
		getStatementDocFunc: func(ctx context.Context, in *coreinvestv1.GetStatementDocumentRequest) (*coreinvestv1.GetStatementDocumentResponse, error) {
			assert.Equal(t, "cust-777", in.CustomerID)
			assert.Equal(t, "stmt-abc-123", in.StatementID)

			return &coreinvestv1.GetStatementDocumentResponse{
				Statement: &coreinvestv1.CustomerStatement{
					StatementID:   "stmt-abc-123",
					CustomerID:    "cust-777",
					PortfolioID:   "port-777",
					StatementType: "monthly",
					Period:        "2026-03",
					Status:        "generated",
				},
				PDFBytes: []byte("%PDF-1.4 Real Dynamic Statement Content"),
			}, nil
		},
	}

	srv := NewServer(Config{})
	srv.SetCoreInvestClient(mockCI)
	ctx := context.Background()

	res, err := srv.DownloadStatement(ctx, &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-777",
		StatementID: "stmt-abc-123",
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "application/pdf", res.ContentType)
	assert.Equal(t, "statement-stmt-abc-123.pdf", res.FileName)
	assert.Equal(t, []byte("%PDF-1.4 Real Dynamic Statement Content"), res.PDFBytes)
	require.NotNil(t, res.Statement)
	assert.Equal(t, "stmt-abc-123", res.Statement.StatementID)
	assert.Equal(t, "cust-777", res.Statement.CustomerID)
	assert.Equal(t, "monthly", res.Statement.StatementType)
}

func TestDownloadStatement_CoreInvestError(t *testing.T) {
	mockCI := &mockCoreInvestClient{
		getStatementDocFunc: func(ctx context.Context, in *coreinvestv1.GetStatementDocumentRequest) (*coreinvestv1.GetStatementDocumentResponse, error) {
			return nil, errors.New("database connection timeout")
		},
	}

	srv := NewServer(Config{})
	srv.SetCoreInvestClient(mockCI)
	ctx := context.Background()

	res, err := srv.DownloadStatement(ctx, &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-777",
		StatementID: "stmt-nonexistent",
	})
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "failed to retrieve statement: database connection timeout")
}

func TestRegisterCustomer_Lifecycle(t *testing.T) {
	ctx := context.Background()

	// 1. Invalid input (nil request)
	srv := NewServer(Config{})
	_, err := srv.RegisterCustomer(ctx, nil)
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// 2. Mock fallback (ciClient == nil)
	resMock, err := srv.RegisterCustomer(ctx, &customerbllv1.RegisterCustomerRequest{
		FullName: "Tabby Cat",
		Email:    "tabby@oci.local",
	})
	require.NoError(t, err)
	require.NotNil(t, resMock.Result)
	assert.Equal(t, "Tabby Cat", resMock.Result.Name)
	assert.Equal(t, "active", resMock.Result.Status)

	// 3. CoreInvest connected success
	mockCI := &mockCoreInvestClient{
		registerCustFunc: func(ctx context.Context, in *coreinvestv1.RegisterCustomerRequest) (*coreinvestv1.RegisterCustomerResponse, error) {
			return &coreinvestv1.RegisterCustomerResponse{
				CustomerID:  "cust-registered-01",
				Name:        in.Name,
				Email:       in.Email,
				PortfolioID: "port-registered-01",
				Status:      "active",
			}, nil
		},
	}
	srv.SetCoreInvestClient(mockCI)
	resCI, err := srv.RegisterCustomer(ctx, &customerbllv1.RegisterCustomerRequest{
		FullName: "Tabby Cat",
		Email:    "tabby@oci.local",
	})
	require.NoError(t, err)
	assert.Equal(t, "cust-registered-01", resCI.Result.CustomerID)
}

func TestRegisterCustomer_IdentityProvisioned(t *testing.T) {
	var gotPath, gotUsername, gotEmail, gotPassword, gotOrg string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body struct {
			Username string `json:"username"`
			Email    struct {
				Email string `json:"email"`
			} `json:"email"`
			Password struct {
				Password string `json:"password"`
			} `json:"password"`
			Organization struct {
				OrgID string `json:"orgId"`
			} `json:"organization"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotUsername, gotEmail, gotPassword, gotOrg = body.Username, body.Email.Email, body.Password.Password, body.Organization.OrgID
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"userId":"179305834397872194"}`)
	}))
	t.Cleanup(srv.Close)

	mockCI := &mockCoreInvestClient{
		registerCustFunc: func(ctx context.Context, in *coreinvestv1.RegisterCustomerRequest) (*coreinvestv1.RegisterCustomerResponse, error) {
			return &coreinvestv1.RegisterCustomerResponse{
				CustomerID:  "cust-identity-01",
				Name:        in.Name,
				Email:       in.Email,
				PortfolioID: "port-identity-01",
				Status:      "active",
			}, nil
		},
	}
	srvBll := NewServer(Config{})
	srvBll.SetCoreInvestClient(mockCI)
	srvBll.SetIdentityClient(zitadel.NewClient(zitadel.Config{
		BaseURL:        srv.URL,
		OrganizationID: "org-42",
		Token:          "sa-pat-test",
	}))
	defer srvBll.Close()

	res, err := srvBll.RegisterCustomer(context.Background(), &customerbllv1.RegisterCustomerRequest{
		FullName: "Tabby Cat",
		Email:    "tabby@oci.local",
		Password: "Str0ng-Pass!",
	})
	require.NoError(t, err)
	require.NotNil(t, res.Result)
	assert.Equal(t, "cust-identity-01", res.Result.CustomerID)

	assert.Equal(t, "/v2beta/users/human", gotPath)
	assert.Equal(t, "cust-identity-01", gotUsername)
	assert.Equal(t, "tabby@oci.local", gotEmail)
	assert.Equal(t, "Str0ng-Pass!", gotPassword)
	assert.Equal(t, "org-42", gotOrg)
}

func TestRegisterCustomer_IdentityProvisioningFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"code":6,"message":"Already exists: User"}`)
	}))
	t.Cleanup(srv.Close)

	mockCI := &mockCoreInvestClient{
		registerCustFunc: func(ctx context.Context, in *coreinvestv1.RegisterCustomerRequest) (*coreinvestv1.RegisterCustomerResponse, error) {
			return &coreinvestv1.RegisterCustomerResponse{
				CustomerID:  "cust-identity-02",
				Name:        in.Name,
				Email:       in.Email,
				PortfolioID: "port-identity-02",
				Status:      "active",
			}, nil
		},
	}
	srvBll := NewServer(Config{})
	srvBll.SetCoreInvestClient(mockCI)
	srvBll.SetIdentityClient(zitadel.NewClient(zitadel.Config{
		BaseURL:        srv.URL,
		OrganizationID: "org-42",
		Token:          "sa-pat-test",
	}))
	defer srvBll.Close()

	_, err := srvBll.RegisterCustomer(context.Background(), &customerbllv1.RegisterCustomerRequest{
		FullName: "Tabby Cat",
		Email:    "tabby@oci.local",
		Password: "Str0ng-Pass!",
	})
	require.Error(t, err)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "identity provisioning failed")
}

func TestRegisterCustomer_IdentityRequiresPasswordWhenConfigured(t *testing.T) {
	srvBll := NewServer(Config{})
	srvBll.SetIdentityClient(zitadel.NewClient(zitadel.Config{
		BaseURL:        "http://127.0.0.1:1",
		OrganizationID: "org-42",
		Token:          "sa-pat-test",
	}))
	defer srvBll.Close()

	_, err := srvBll.RegisterCustomer(context.Background(), &customerbllv1.RegisterCustomerRequest{
		FullName: "Tabby Cat",
		Email:    "tabby@oci.local",
	})
	require.Error(t, err)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "password is required")
}

func TestCloseAccount_Lifecycle(t *testing.T) {
	ctx := context.Background()

	// 1. Invalid input (empty customer_id)
	srv := NewServer(Config{})
	_, err := srv.CloseAccount(ctx, &customerbllv1.CloseAccountRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// 2. Mock fallback
	resMock, err := srv.CloseAccount(ctx, &customerbllv1.CloseAccountRequest{
		CustomerID:           "cust-99",
		PortfolioID:          "port-99",
		DestinationAccountID: "acc-dest-99",
	})
	require.NoError(t, err)
	assert.Equal(t, "closed", resMock.Result.AccountStatus)

	// 3. CoreInvest connected
	mockCI := &mockCoreInvestClient{
		closeAccountFunc: func(ctx context.Context, in *coreinvestv1.CloseAndLiquidateAccountRequest) (*coreinvestv1.CloseAndLiquidateAccountResponse, error) {
			return &coreinvestv1.CloseAndLiquidateAccountResponse{
				CustomerID:    in.CustomerID,
				AccountStatus: "closed",
			}, nil
		},
	}
	srv.SetCoreInvestClient(mockCI)
	resCI, err := srv.CloseAccount(ctx, &customerbllv1.CloseAccountRequest{CustomerID: "cust-99"})
	require.NoError(t, err)
	assert.Equal(t, "closed", resCI.Result.AccountStatus)
}

func TestGDPRErasure_Lifecycle(t *testing.T) {
	ctx := context.Background()

	// 1. ExecuteGDPR - Validation
	srv := NewServer(Config{})
	_, err := srv.ExecuteGDPRErasure(ctx, &customerbllv1.ExecuteGDPRErasureRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// 2. ExecuteGDPR - Mock fallback
	resMock, err := srv.ExecuteGDPRErasure(ctx, &customerbllv1.ExecuteGDPRErasureRequest{
		CustomerID: "cust-gdpr-1",
		Email:      "privacy@oci.local",
	})
	require.NoError(t, err)
	assert.Equal(t, "erased", resMock.Certificate.Status)

	// 3. GetGDPRCertificate - Validation
	_, err = srv.GetGDPRCertificate(ctx, &customerbllv1.GetGDPRCertificateRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// 4. GetGDPRCertificate - Mock fallback
	resCert, err := srv.GetGDPRCertificate(ctx, &customerbllv1.GetGDPRCertificateRequest{
		CertificateID: "cert-001",
		CustomerID:    "cust-gdpr-1",
		Email:         "privacy@oci.local",
	})
	require.NoError(t, err)
	assert.Equal(t, "cert-001", resCert.Certificate.CertificateID)
	assert.NotEmpty(t, resCert.PDFBytes)
}

func TestGenerateAndListStatements_Lifecycle(t *testing.T) {
	ctx := context.Background()

	// 1. GenerateStatement validation
	srv := NewServer(Config{})
	_, err := srv.GenerateStatement(ctx, nil)
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// 2. GenerateStatement - Mock fallback
	resGen, err := srv.GenerateStatement(ctx, &customerbllv1.GenerateStatementRequest{
		CustomerID:  "cust-stmt-1",
		PortfolioID: "port-stmt-1",
		Type:        "monthly",
	})
	require.NoError(t, err)
	assert.Equal(t, "generated", resGen.Statement.Status)

	// 3. GenerateStatement - CoreInvest monthly & 1099b
	mockCI := &mockCoreInvestClient{
		generateMonthlyFunc: func(ctx context.Context, in *coreinvestv1.GenerateMonthlyStatementRequest) (*coreinvestv1.GenerateMonthlyStatementResponse, error) {
			return &coreinvestv1.GenerateMonthlyStatementResponse{
				Statement: &coreinvestv1.CustomerStatement{StatementID: "stmt-m-1"},
				PDFBytes:  []byte("%PDF-monthly"),
			}, nil
		},
		generate1099BFunc: func(ctx context.Context, in *coreinvestv1.GenerateForm1099BRequest) (*coreinvestv1.GenerateForm1099BResponse, error) {
			return &coreinvestv1.GenerateForm1099BResponse{
				Statement: &coreinvestv1.CustomerStatement{StatementID: "stmt-1099-1"},
				PDFBytes:  []byte("%PDF-1099b"),
			}, nil
		},
		listStatementsFunc: func(ctx context.Context, in *coreinvestv1.ListStatementsRequest) (*coreinvestv1.ListStatementsResponse, error) {
			return &coreinvestv1.ListStatementsResponse{
				Statements: []*coreinvestv1.CustomerStatement{
					{StatementID: "stmt-m-1"},
				},
			}, nil
		},
	}
	srv.SetCoreInvestClient(mockCI)

	resM, err := srv.GenerateStatement(ctx, &customerbllv1.GenerateStatementRequest{Type: "monthly"})
	require.NoError(t, err)
	assert.Equal(t, "stmt-m-1", resM.Statement.StatementID)

	res1099, err := srv.GenerateStatement(ctx, &customerbllv1.GenerateStatementRequest{Type: "form_1099b"})
	require.NoError(t, err)
	assert.Equal(t, "stmt-1099-1", res1099.Statement.StatementID)

	resList, err := srv.ListStatements(ctx, &customerbllv1.ListStatementsRequest{CustomerID: "cust-stmt-1"})
	require.NoError(t, err)
	assert.Len(t, resList.Statements, 1)

	// 4. GenerateBatchStatements - CoreInvest nil check
	srvNoCI := NewServer(Config{})
	_, err = srvNoCI.GenerateBatchStatements(ctx, &customerbllv1.GenerateBatchStatementsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

type mockBlobStore struct {
	blobs map[string][]byte
}

func (m *mockBlobStore) EnsureBuckets(_ context.Context, _ ...string) error { return nil }
func (m *mockBlobStore) PutBlob(_ context.Context, bucket, key, contentType string, data []byte) (*blobstoreS3.BlobMetadata, error) {
	if m.blobs == nil {
		m.blobs = make(map[string][]byte)
	}
	m.blobs[bucket+"/"+key] = append([]byte(nil), data...)
	return &blobstoreS3.BlobMetadata{Bucket: bucket, Key: key, ContentType: contentType, SizeBytes: int64(len(data))}, nil
}
func (m *mockBlobStore) GetBlob(_ context.Context, bucket, key string) ([]byte, error) {
	if b, ok := m.blobs[bucket+"/"+key]; ok {
		return b, nil
	}
	return nil, errors.New("not found")
}
func (m *mockBlobStore) PresignGetURL(_ context.Context, bucket, key string, _ time.Duration) (string, error) {
	return "http://s3.oci.local/" + bucket + "/" + key + "?X-Amz-Signature=deadbeef", nil
}
func (m *mockBlobStore) DeleteBlob(_ context.Context, bucket, key string) error {
	delete(m.blobs, bucket+"/"+key)
	return nil
}
func (m *mockBlobStore) ListBlobs(_ context.Context, bucket, prefix string) ([]string, error) {
	var keys []string
	for k := range m.blobs {
		if strings.HasPrefix(k, bucket+"/"+prefix) {
			keys = append(keys, strings.TrimPrefix(k, bucket+"/"))
		}
	}
	return keys, nil
}

func TestStatements_BlobStoreUploadAndDownload(t *testing.T) {
	bs := &mockBlobStore{blobs: make(map[string][]byte)}
	mockCI := &mockCoreInvestClient{
		generateMonthlyFunc: func(ctx context.Context, in *coreinvestv1.GenerateMonthlyStatementRequest) (*coreinvestv1.GenerateMonthlyStatementResponse, error) {
			return &coreinvestv1.GenerateMonthlyStatementResponse{
				Statement: &coreinvestv1.CustomerStatement{StatementID: "stmt-s3-1"},
				PDFBytes:  []byte("%PDF-1.4 Garage S3 Stored"),
			}, nil
		},
		// The domain still holds the statement, so the cached copy is
		// allowed to be served with a fresh download capability.
		getStatementDocFunc: func(ctx context.Context, in *coreinvestv1.GetStatementDocumentRequest) (*coreinvestv1.GetStatementDocumentResponse, error) {
			return &coreinvestv1.GetStatementDocumentResponse{
				Statement: &coreinvestv1.CustomerStatement{StatementID: "stmt-s3-1"},
				PDFBytes:  []byte("%PDF-1.4 Garage S3 Stored"),
			}, nil
		},
	}

	srv := NewServer(Config{BlobStore: bs})
	srv.SetCoreInvestClient(mockCI)

	genRes, err := srv.GenerateStatement(context.Background(), &customerbllv1.GenerateStatementRequest{
		CustomerID: "cust-s3",
		Type:       "monthly",
	})
	require.NoError(t, err)
	assert.Equal(t, "stmt-s3-1", genRes.Statement.StatementID)
	assert.Equal(t, []byte("%PDF-1.4 Garage S3 Stored"), bs.blobs["oci-statements/statements/cust-s3/stmt-s3-1.pdf"])

	// DownloadStatement should serve cached bytes directly from blobStore
	dlRes, err := srv.DownloadStatement(context.Background(), &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-s3",
		StatementID: "stmt-s3-1",
	})
	require.NoError(t, err)
	assert.Equal(t, []byte("%PDF-1.4 Garage S3 Stored"), dlRes.PDFBytes)
}

func TestGenerateBatchStatements_StoresStatementObjects(t *testing.T) {
	bs := &mockBlobStore{blobs: make(map[string][]byte)}
	mockCI := &mockCoreInvestClient{
		listPortfoliosFunc: func(ctx context.Context, in *coreinvestv1.ListPortfoliosRequest) (*coreinvestv1.ListPortfoliosResponse, error) {
			return &coreinvestv1.ListPortfoliosResponse{
				Portfolios: []*coreinvestv1.Portfolio{
					{PortfolioID: "port-1", CustomerID: "cust-1"},
					{PortfolioID: "port-2", CustomerID: "cust-2"},
				},
			}, nil
		},
		generateMonthlyFunc: func(ctx context.Context, in *coreinvestv1.GenerateMonthlyStatementRequest) (*coreinvestv1.GenerateMonthlyStatementResponse, error) {
			return &coreinvestv1.GenerateMonthlyStatementResponse{
				Statement: &coreinvestv1.CustomerStatement{
					StatementID: "stmt-batch-" + in.PortfolioID,
					CustomerID:  in.CustomerID,
					PortfolioID: in.PortfolioID,
					Status:      "generated",
				},
				PDFBytes: []byte("%PDF-1.4 Scheduled Batch Statement"),
			}, nil
		},
	}

	srv := NewServer(Config{BlobStore: bs})
	srv.SetCoreInvestClient(mockCI)

	res, err := srv.GenerateBatchStatements(context.Background(), &customerbllv1.GenerateBatchStatementsRequest{
		Year:   2025,
		Month:  10,
		Period: "2025-10",
	})
	require.NoError(t, err)
	assert.Equal(t, "2025-10", res.Period)
	assert.Equal(t, int32(2), res.TotalPortfolios)

	// Each scheduled statement must create an object in storage.
	assert.Equal(t, []byte("%PDF-1.4 Scheduled Batch Statement"), bs.blobs["oci-statements/statements/cust-1/stmt-batch-port-1.pdf"])
	assert.Equal(t, []byte("%PDF-1.4 Scheduled Batch Statement"), bs.blobs["oci-statements/statements/cust-2/stmt-batch-port-2.pdf"])
}

func TestStatementID_PathTraversalRejected(t *testing.T) {
	bs := &mockBlobStore{blobs: make(map[string][]byte)}
	srv := NewServer(Config{BlobStore: bs})

	// A dot-segment identifier must not resolve outside the customer prefix.
	_, err := srv.DownloadStatement(context.Background(), &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-1",
		StatementID: "../victim/stmt-id",
	})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// Backslash separators are rejected as well.
	_, err = srv.DownloadStatement(context.Background(), &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-1",
		StatementID: "..\\victim\\stmt-id",
	})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// No object may have been written for the rejected identifiers.
	assert.Empty(t, bs.blobs)

	// statementBlobKey refuses to build customer-scoped keys from unsafe
	// segments, including customer identifiers.
	_, ok := statementBlobKey("cust-1", "../victim/stmt-id")
	assert.False(t, ok)
	_, ok = statementBlobKey("../victim", "stmt-1")
	assert.False(t, ok)
	key, ok := statementBlobKey("cust-1", "stmt-1")
	require.True(t, ok)
	assert.Equal(t, "statements/cust-1/stmt-1.pdf", key)
}

func TestGDPR_ErasurePurgesStatementObjectsAndBlocksDownloads(t *testing.T) {
	bs := &mockBlobStore{blobs: make(map[string][]byte)}
	// Pre-seed persisted statement PDFs (personal data) for the customer.
	bs.blobs["oci-statements/statements/cust-gdpr/statement-1.pdf"] = []byte("%PDF-1.4 personal data 1")
	bs.blobs["oci-statements/statements/cust-gdpr/statement-2.pdf"] = []byte("%PDF-1.4 personal data 2")
	// A different customer's objects must survive the sweep.
	bs.blobs["oci-statements/statements/cust-other/statement-1.pdf"] = []byte("%PDF-1.4 other customer")

	srv := NewServer(Config{BlobStore: bs})
	ctx := context.Background()

	// 1. Erasure removes the customer's statement objects before reporting
	//    completion.
	res, err := srv.ExecuteGDPRErasure(ctx, &customerbllv1.ExecuteGDPRErasureRequest{
		CustomerID: "cust-gdpr",
		Email:      "erased@oci.local",
	})
	require.NoError(t, err)
	require.NotNil(t, res.Certificate)
	assert.NotContains(t, bs.blobs, "oci-statements/statements/cust-gdpr/statement-1.pdf")
	assert.NotContains(t, bs.blobs, "oci-statements/statements/cust-gdpr/statement-2.pdf")
	assert.Contains(t, bs.blobs, "oci-statements/statements/cust-other/statement-1.pdf")

	// 2. Download capabilities are never reissued after erasure, even when
	//    cached bytes could still be addressed.
	_, err = srv.DownloadStatement(ctx, &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-gdpr",
		StatementID: "statement-1",
	})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestDownloadStatement_CacheHitConsultsDomainState(t *testing.T) {
	bs := &mockBlobStore{blobs: make(map[string][]byte)}
	bs.blobs["oci-statements/statements/cust-cache/stmt-c-1.pdf"] = []byte("%PDF-1.4 cached bytes")

	// Domain reports the statement erased: the cached copy must not be served.
	mockCI := &mockCoreInvestClient{
		getStatementDocFunc: func(ctx context.Context, in *coreinvestv1.GetStatementDocumentRequest) (*coreinvestv1.GetStatementDocumentResponse, error) {
			return nil, errors.New("statement scrubbed by gdpr erasure")
		},
	}
	srv := NewServer(Config{BlobStore: bs})
	srv.SetCoreInvestClient(mockCI)

	_, err := srv.DownloadStatement(context.Background(), &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-cache",
		StatementID: "stmt-c-1",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to verify statement state")

	// Domain still holds the statement: cached bytes are served with a fresh
	// download capability.
	mockCI.getStatementDocFunc = func(ctx context.Context, in *coreinvestv1.GetStatementDocumentRequest) (*coreinvestv1.GetStatementDocumentResponse, error) {
		return &coreinvestv1.GetStatementDocumentResponse{
			Statement: &coreinvestv1.CustomerStatement{StatementID: "stmt-c-1"},
			PDFBytes:  []byte("%PDF-1.4 dynamic"),
		}, nil
	}
	res, err := srv.DownloadStatement(context.Background(), &customerbllv1.DownloadStatementRequest{
		CustomerID:  "cust-cache",
		StatementID: "stmt-c-1",
	})
	require.NoError(t, err)
	assert.Equal(t, []byte("%PDF-1.4 cached bytes"), res.PDFBytes)
	assert.NotEmpty(t, res.DownloadURL)
}
