module github.com/KaroliniRPedrozo/ticketing/services/events

go 1.23

require (
	github.com/KaroliniRPedrozo/ticketing/pkg v0.0.0
	github.com/go-chi/chi/v5 v5.1.0
	github.com/jackc/pgx/v5 v5.7.1
	github.com/stretchr/testify v1.12.1
)

require (
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.27.0 // indirect
	golang.org/x/sync v0.8.0 // indirect
	golang.org/x/text v0.18.0 // indirect
)

// pkg e o modulo compartilhado do monorepo (correlation, resilience,
// metrics, ratelimit, authjwt). No Docker ele e copiado junto.
replace github.com/KaroliniRPedrozo/ticketing/pkg => ../../pkg
