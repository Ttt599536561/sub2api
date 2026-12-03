//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestObsoleteQQControlsDoNotReenableAdmissions(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{"qq_binding_enabled": "false", "qq_image_enabled": "false"})
	rec := doUpdateSettings(t, h, map[string]any{"site_name": "test", "qq_binding_enabled": true, "qq_image_enabled": true}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var result struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	for _, key := range []string{"qq_binding_enabled", "qq_image_enabled"} {
		require.Equal(t, "false", repo.values[key])
		require.NotContains(t, result.Data, key)
	}
}
