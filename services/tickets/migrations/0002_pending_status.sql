-- Parte 2: reserva "pending" quando o events-service esta fora (fallback do
-- circuit breaker). A venda so vira "confirmed" depois de o events-service
-- confirmar o evento ao vivo; senao vira "cancelled".
ALTER TABLE tickets DROP CONSTRAINT IF EXISTS tickets_status_check;
ALTER TABLE tickets ADD CONSTRAINT tickets_status_check
    CHECK (status IN ('confirmed', 'pending', 'cancelled'));

CREATE INDEX IF NOT EXISTS idx_tickets_pending ON tickets (created_at) WHERE status = 'pending';
