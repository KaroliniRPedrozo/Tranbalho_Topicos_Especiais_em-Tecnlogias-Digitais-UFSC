package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_ChaveJWTObrigatoriaEForte(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")

	t.Setenv("JWT_SIGNING_KEY", "")
	_, err := Load()
	assert.ErrorContains(t, err, "JWT_SIGNING_KEY")

	t.Setenv("JWT_SIGNING_KEY", "curta")
	_, err = Load()
	assert.ErrorContains(t, err, "JWT_SIGNING_KEY")
}

func TestLoad_PadroesDaParte2(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	cfg, err := Load()
	require.NoError(t, err)

	assert.Equal(t, 3, cfg.ViaCEPMaxAttempts)
	assert.Equal(t, 5, cfg.ViaCEPBreakerThreshold)
	assert.Equal(t, 30*time.Second, cfg.ViaCEPBreakerOpenFor)
	assert.Equal(t, 1.0, cfg.AddressRateLimitRPS)
	assert.Equal(t, 5, cfg.AddressRateLimitBurst)
	assert.Equal(t, "auth-service", cfg.JWTIssuer)
	assert.Equal(t, "events-service", cfg.JWTAudience)
}
