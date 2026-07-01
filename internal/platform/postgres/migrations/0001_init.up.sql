-- Accounts: balance is stored in centavos (BIGINT). The CHECK is a last line of
-- defence: even a bug in the application layer cannot persist a negative balance.
CREATE TABLE IF NOT EXISTS accounts (
    id         UUID PRIMARY KEY,
    number     TEXT NOT NULL UNIQUE,
    holder     TEXT NOT NULL,
    balance    BIGINT NOT NULL DEFAULT 0 CHECK (balance >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Transactions are an append-only ledger. The row doubles as the idempotency
-- record: idempotency_key is UNIQUE, so writing the transaction and claiming the
-- key are one atomic act.
CREATE TABLE IF NOT EXISTS transactions (
    id                UUID PRIMARY KEY,
    idempotency_key   TEXT NOT NULL,
    request_hash      TEXT NOT NULL,
    end_to_end_id     TEXT NOT NULL,
    source_account_id UUID NOT NULL REFERENCES accounts (id),
    dest_account_id   UUID REFERENCES accounts (id),
    amount_cents      BIGINT NOT NULL CHECK (amount_cents > 0),
    type              TEXT NOT NULL,
    status            TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_transactions_idempotency_key UNIQUE (idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_transactions_source ON transactions (source_account_id);
CREATE INDEX IF NOT EXISTS idx_transactions_dest ON transactions (dest_account_id);
CREATE INDEX IF NOT EXISTS idx_transactions_created_at ON transactions (created_at);
