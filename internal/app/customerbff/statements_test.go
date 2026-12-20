package customerbff

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	coreinvestv1 "github.com/orange-cat-investments/oci/pkg/gen/go/core_invest/v1"
	customerbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/customer_bll/v1"
	"github.com/orange-cat-investments/oci/pkg/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type captureStatementBLL struct {
	customerbllv1.CustomerBLLServiceClient
	lastReq *customerbllv1.GenerateStatementRequest
}

func (m *captureStatementBLL) GenerateStatement(_ context.Context, in *customerbllv1.GenerateStatementRequest) (*customerbllv1.GenerateStatementResponse, error) {
	m.lastReq = in
	return &customerbllv1.GenerateStatementResponse{
		Statement: &coreinvestv1.CustomerStatement{
			StatementID:   "stmt-1",
			CustomerID:    in.CustomerID,
			StatementType: in.Type,
			Period:        "2026-03",
			GeneratedAt:   "2026-03-31T00:00:00Z",
		},
	}, nil
}

func TestHandleGenerateStatementNormalizesRequestShapes(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantType  string
		wantYear  int32
		wantMonth int32
	}{
		{
			name:      "canonical form_1099b",
			body:      `{"type":"form_1099b","year":2025}`,
			wantType:  "form_1099b",
			wantYear:  2025,
			wantMonth: 0,
		},
		{
			name:      "legacy 1099_b with tax_year",
			body:      `{"type":"1099_b","tax_year":2025}`,
			wantType:  "form_1099b",
			wantYear:  2025,
			wantMonth: 0,
		},
		{
			name:      "legacy monthly with period_year and period_month",
			body:      `{"type":"monthly","period_year":2026,"period_month":3}`,
			wantType:  "monthly_summary",
			wantYear:  2026,
			wantMonth: 3,
		},
		{
			name:      "canonical monthly_summary",
			body:      `{"type":"monthly_summary","year":2026,"month":4}`,
			wantType:  "monthly_summary",
			wantYear:  2026,
			wantMonth: 4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bll := &captureStatementBLL{}
			bff := NewCustomerBFF(bll, nil)

			sess := &CustomerSession{CustomerID: "11111111-1111-7111-8111-111111111111"}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/customer/statements/generate", strings.NewReader(tc.body))
			req = req.WithContext(session.WithCustomerSession(req.Context(), sess))
			rec := httptest.NewRecorder()

			bff.handleGenerateStatement(rec, req)

			require.Equal(t, http.StatusCreated, rec.Code)
			require.NotNil(t, bll.lastReq)
			assert.Equal(t, tc.wantType, bll.lastReq.Type)
			assert.Equal(t, tc.wantYear, bll.lastReq.Year)
			assert.Equal(t, tc.wantMonth, bll.lastReq.Month)
		})
	}
}
