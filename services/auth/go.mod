module github.com/KaroliniRPedrozo/ticketing/services/auth

go 1.23

require (
	github.com/KaroliniRPedrozo/ticketing/pkg v0.0.0
	github.com/go-chi/chi/v5 v5.1.0
)

require github.com/golang-jwt/jwt/v5 v5.3.1 // indirect

// pkg e o modulo compartilhado do monorepo. No Docker ele e copiado junto.
replace github.com/KaroliniRPedrozo/ticketing/pkg => ../../pkg
