package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
)

// TicketRepository isola o SQL do tickets-service. So mexe no banco
// tickets-db; nunca le tabelas do events-service.
type TicketRepository struct {
	pool *pgxpool.Pool
}

func NewTicketRepository(pool *pgxpool.Pool) *TicketRepository {
	return &TicketRepository{pool: pool}
}

const ticketColumns = `id, event_id, event_name, quantity, buyer_email, unit_price_cents, total_cents, status, created_at`

func scanTicket(row pgx.Row) (domain.Ticket, error) {
	var t domain.Ticket
	err := row.Scan(&t.ID, &t.EventID, &t.EventName, &t.Quantity, &t.BuyerEmail,
		&t.UnitPriceCents, &t.TotalCents, &t.Status, &t.CreatedAt)
	return t, err
}

// CreateWithinCapacity grava o ingresso dentro de uma transacao. O advisory
// lock por evento serializa compras concorrentes do MESMO evento: sem ele,
// duas compras simultaneas poderiam ler a mesma soma e vender alem da
// capacidade.
func (r *TicketRepository) CreateWithinCapacity(ctx context.Context, t domain.Ticket, capacity int32) (domain.Ticket, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.Ticket{}, fmt.Errorf("abrindo transacao: %w", err)
	}
	// Garante o rollback em qualquer saida com erro. Depois do Commit o
	// Rollback devolve ErrTxClosed, que e esperado; qualquer outro erro vai
	// para o log em vez de ser ignorado.
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			logging.From(ctx).Error("falha no rollback", slog.String("erro", rbErr.Error()))
		}
	}()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, t.EventID); err != nil {
		return domain.Ticket{}, fmt.Errorf("travando evento: %w", err)
	}

	var sold int64
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(SUM(quantity), 0) FROM tickets WHERE event_id = $1 AND status IN ('confirmed', 'pending')`,
		t.EventID).Scan(&sold); err != nil {
		return domain.Ticket{}, fmt.Errorf("somando ingressos vendidos: %w", err)
	}
	if sold+int64(t.Quantity) > int64(capacity) {
		return domain.Ticket{}, domain.ErrSoldOut
	}

	created, err := scanTicket(tx.QueryRow(ctx, `
		INSERT INTO tickets (event_id, event_name, quantity, buyer_email, unit_price_cents, total_cents, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING `+ticketColumns,
		t.EventID, t.EventName, t.Quantity, t.BuyerEmail, t.UnitPriceCents, t.TotalCents, t.Status))
	if err != nil {
		return domain.Ticket{}, fmt.Errorf("inserindo ingresso: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Ticket{}, fmt.Errorf("confirmando transacao: %w", err)
	}
	return created, nil
}

// GetByID diferencia "nao existe" (domain.ErrNotFound -> 404) de falha de
// banco (erro embrulhado -> 500).
func (r *TicketRepository) GetByID(ctx context.Context, id string) (domain.Ticket, error) {
	t, err := scanTicket(r.pool.QueryRow(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Ticket{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Ticket{}, fmt.Errorf("buscando ingresso: %w", err)
	}
	return t, nil
}

// ListPending devolve as reservas pendentes mais antigas primeiro.
func (r *TicketRepository) ListPending(ctx context.Context, limit int) ([]domain.Ticket, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT `+ticketColumns+` FROM tickets WHERE status = 'pending' ORDER BY created_at LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("listando reservas pendentes: %w", err)
	}
	defer rows.Close()

	var out []domain.Ticket
	for rows.Next() {
		t, err := scanTicket(rows)
		if err != nil {
			return nil, fmt.Errorf("lendo reserva pendente: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterando reservas pendentes: %w", err)
	}
	return out, nil
}

// ResolvePending so altera reservas que ainda estao pendentes (o WHERE evita
// que duas rodadas concorrentes resolvam a mesma reserva de formas diferentes).
func (r *TicketRepository) ResolvePending(ctx context.Context, id, status string) error {
	if _, err := r.pool.Exec(ctx,
		`UPDATE tickets SET status = $2 WHERE id = $1 AND status = 'pending'`, id, status); err != nil {
		return fmt.Errorf("resolvendo reserva %s: %w", id, err)
	}
	return nil
}

// Ping e usado pelo /readyz.
func (r *TicketRepository) Ping(ctx context.Context) error { return r.pool.Ping(ctx) }
