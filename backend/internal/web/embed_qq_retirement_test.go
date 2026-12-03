//go:build embed

package web

import (
	"strings"
	"testing"
)

// A stale Vite chunk is still directly served if it was included by go:embed.
func TestEmbeddedSiteExcludesRetiredQQUserPages(t *testing.T) {
	entries, err := frontendFS.ReadDir("dist/assets")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "QQBindView-") || strings.HasPrefix(entry.Name(), "QQOrdersView-") || strings.HasPrefix(entry.Name(), "ArchivedQQImageView-") {
			t.Errorf("retired page still embedded: %s", entry.Name())
		}
	}
}
