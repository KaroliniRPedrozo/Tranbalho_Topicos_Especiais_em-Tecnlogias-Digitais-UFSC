-- Banco proprio do tickets-service. Nao existe chave estrangeira para a
-- tabela de eventos: ela mora em OUTRO banco (events-db). O vinculo e so o
-- event_id, validado via chamada HTTP autenticada ao events-service.
CREATE TABLE IF NOT EXISTS tickets (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    event_id         UUID        NOT NULL,
    event_name       TEXT        NOT NULL,
    quantity         INTEGER     NOT NULL CHECK (quantity > 0),
    buyer_email      TEXT        NOT NULL,
    unit_price_cents BIGINT      NOT NULL CHECK (unit_price_cents >= 0),
    total_cents      BIGINT      NOT NULL CHECK (total_cents >= 0),
    status           TEXT        NOT NULL DEFAULT 'confirmed'
                     CHECK (status IN ('confirmed', 'cancelled')),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_tickets_event_id ON tickets (event_id);
