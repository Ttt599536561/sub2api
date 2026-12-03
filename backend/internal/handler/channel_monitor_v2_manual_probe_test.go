package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type channelMonitorManualProbeStub struct {
	t      *testing.T
	called bool
	actor  string
	err    error
}

func (stub *channelMonitorManualProbeStub) RunManualProbe(_ context.Context, groupID int64, version int, actor, key string) (string, error) {
	stub.t.Helper()
	require.EqualValues(stub.t, 42, groupID)
	require.Equal(stub.t, 7, version)
	require.Equal(stub.t, "manual-001", key)
	stub.called, stub.actor = true, actor
	return "success", stub.err
}

func TestChannelMonitorV2ManualProbeHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, role, id, body, key string
		principal                 *adminaccess.Principal
		err                       error
		want                      int
		actor                     string
	}{
		{name: "anonymous", id: "42", body: `{"config_version":7}`, key: "manual-001", want: 401},
		{name: "ordinary user", role: "user", id: "42", body: `{"config_version":7}`, key: "manual-001", want: 403},
		{name: "restricted key", role: "admin", id: "42", body: `{"config_version":7}`, key: "manual-001", principal: &adminaccess.Principal{KeyID: "restricted-3"}, want: 403},
		{name: "invalid id", role: "admin", id: "bad", body: `{"config_version":7}`, key: "manual-001", want: 400},
		{name: "missing version", role: "admin", id: "42", body: "{}", key: "manual-001", want: 400},
		{name: "missing key", role: "admin", id: "42", body: `{"config_version":7}`, want: 400},
		{name: "admin", role: "admin", id: "42", body: `{"config_version":7}`, key: "manual-001", want: 200, actor: "admin:9"},
		{name: "full key", role: "admin", id: "42", body: `{"config_version":7}`, key: "manual-001", principal: &adminaccess.Principal{KeyID: "k3", Policy: adminaccess.Policy{FullAccess: true}}, want: 200, actor: "admin-key:k3"},
		{name: "config changed", role: "admin", id: "42", body: `{"config_version":7}`, key: "manual-001", err: service.ErrChannelMonitorV2ConfigConflict, want: 409, actor: "admin:9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/channel-monitor-v2/groups/"+tc.id+"/probe", strings.NewReader(tc.body))
			c.Params = gin.Params{{Key: "id", Value: tc.id}}
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("Idempotency-Key", tc.key)
			if tc.role != "" {
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9})
				c.Set(string(middleware.ContextKeyUserRole), tc.role)
			}
			if tc.principal != nil {
				c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), tc.principal))
			}
			stub := &channelMonitorManualProbeStub{t: t, err: tc.err}
			h := &ChannelMonitorV2Handler{manualProbe: stub}
			h.RunManualProbe(c)
			require.Equal(t, tc.want, recorder.Code)
			require.Equal(t, tc.actor != "", stub.called)
			require.Equal(t, tc.actor, stub.actor)
			if tc.want == 200 {
				require.Contains(t, recorder.Body.String(), `"data":{"group_id":42,"status":"success"}`)
			}
			if tc.want == 409 {
				require.Contains(t, recorder.Body.String(), "CHANNEL_MONITOR_CONFIG_CONFLICT")
			}
		})
	}
}
