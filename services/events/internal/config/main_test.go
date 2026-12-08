package config

import (
	"os"
	"testing"
)

// TestMain define uma chave de teste para todos os testes do pacote; os que
// testam a ausencia da chave sobrescrevem com t.Setenv.
func TestMain(m *testing.M) {
	_ = os.Setenv("JWT_SIGNING_KEY", "chave-de-teste-com-pelo-menos-32-bytes!!")
	os.Exit(m.Run())
}
