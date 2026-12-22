package api

import (
	"testing"

	"github.com/ChocolateNao/darktide-mod-manager/pkg/domain"
	"github.com/stretchr/testify/assert"
)

func TestLoggingConfigLoadsPersistedRedactionFields(t *testing.T) {
	cfg := domain.DefaultConfig()
	cfg.Logging.Redact = []string{"stored_secret"}

	got := loggingConfig(&cfg, LoggingOptions{Redact: []string{"flag_secret"}})
	assert.Contains(t, got.Redact, "stored_secret")
	assert.Contains(t, got.Redact, "flag_secret")
}
