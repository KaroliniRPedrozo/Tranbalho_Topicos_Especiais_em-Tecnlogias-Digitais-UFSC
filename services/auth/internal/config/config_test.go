package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	t.Setenv("AUTH_CLIENTS", "tickets-service=events:read")

	t.Setenv("JWT_SIGNING_KEY", "curta")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "JWT_SIGNING_KEY") {
		t.Fatalf("chave curta deveria falhar: %v", err)
	}

	t.Setenv("JWT_SIGNING_KEY", "chave-de-teste-com-pelo-menos-32-bytes!!")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPPort != "8081" || cfg.TokenTTL != 5*time.Minute || cfg.JWTAudience != "events-service" {
		t.Fatalf("padroes errados: %+v", cfg)
	}

	t.Setenv("AUTH_CLIENTS", "")
	if _, err := Load(); err == nil {
		t.Fatal("AUTH_CLIENTS vazia deveria falhar")
	}
}
