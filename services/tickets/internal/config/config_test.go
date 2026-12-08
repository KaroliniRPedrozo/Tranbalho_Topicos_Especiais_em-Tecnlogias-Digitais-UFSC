package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("CLIENT_SECRET", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CLIENT_SECRET") {
		t.Fatalf("CLIENT_SECRET deveria ser obrigatoria: %v", err)
	}

	t.Setenv("CLIENT_SECRET", "segredo-do-tickets-123")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPPort != "8082" || cfg.ClientID != "tickets-service" || cfg.EventsTimeout != 2*time.Second ||
		cfg.EventsBreakerThreshold != 3 || cfg.EventCacheTTL != 5*time.Minute {
		t.Fatalf("padroes errados: %+v", cfg)
	}

	t.Setenv("DATABASE_URL", "")
	if _, err := Load(); err == nil {
		t.Fatal("DATABASE_URL deveria ser obrigatoria")
	}
}
