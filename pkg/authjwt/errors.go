package authjwt

import "errors"

// Code traduz o erro de autenticacao para o codigo usado no corpo da
// resposta, para o cliente saber o que aconteceu sem receber detalhes
// internos da validacao.
func Code(err error) (code, message string) {
	switch {
	case errors.Is(err, ErrMissingToken):
		return "missing_token", "envie Authorization: Bearer <token>"
	case errors.Is(err, ErrExpiredToken):
		return "token_expired", "token expirado, obtenha um novo no auth-service"
	case errors.Is(err, ErrInsufficientScope):
		return "insufficient_scope", "token valido, mas sem permissao para esta operacao"
	default:
		return "invalid_token", "token invalido"
	}
}
