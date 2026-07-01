# LedgerGo — Motor de Transações e PIX

Serviço em Go que move dinheiro do jeito que um banco precisa: com **idempotência** (não debita duas vezes se o cliente reenviar), **lock em nível de linha** (dois saques no mesmo milissegundo não geram saldo negativo) e **transações ACID** (se algo falhar no meio, nada é persistido pela metade).

Não é `UPDATE saldo = saldo - 100`. É um cofre.

---

## A trindade da fintech

Este serviço é o **cofre** de uma arquitetura de três peças:

```
   Celular
     │  POST /api/pix  (+ JWT, + X-Idempotency-Key)
     ▼
 ┌─────────┐        ┌──────────────┐        ┌──────────────┐
 │ gogate  │ ─────▶ │   LedgerGo   │ ─────▶ │  StreamPulse │ ─────▶ WebSocket
 │(gateway)│  valida│  (este repo) │ evento │ (notificação)│         "você recebeu!"
 └─────────┘   JWT  └──────────────┘        └──────────────┘
   porta            cofre: lock +           push em tempo real
   blindada         idempotência + ACID
```

- **gogate** valida o JWT e repassa a requisição.
- **LedgerGo** gerencia a transação com bloqueios no banco e controle de idempotência, garantindo que ninguém gaste o mesmo dinheiro duas vezes.
- Assim que o PIX é consolidado, o Ledger dispara um evento para o **StreamPulse**, que notifica o cliente via WebSocket.

O LedgerGo só conhece a interface `notifier.Transport`. Por padrão ele usa um webhook HTTP (ou apenas log), e trocar para o cliente gRPC do StreamPulse é implementar essa interface — o esboço está em [`proto/streampulse.proto`](proto/streampulse.proto).

---

## Decisões de engenharia

**Dinheiro é `int64`, nunca `float64`.** `0.1 + 0.2 != 0.3` em ponto flutuante — num ledger isso é processo, não arredondamento. Tudo trafega em **centavos**: R$ 10,00 é `1000`. Veja [`internal/money`](internal/money/money.go).

**Idempotência atômica com a própria transação.** A tabela `transactions` tem `idempotency_key UNIQUE`. Gravar a transação e "reservar" a chave são **o mesmo ato atômico**: é impossível mover o dinheiro sem registrar a chave, ou registrar a chave sem mover o dinheiro. Requisição duplicada bate na constraint e vira replay da resposta original.

**Lock de linha contra double-spending.** O saldo é lido com `SELECT ... FOR UPDATE` — o banco tranca a linha até o commit, então saques concorrentes na mesma conta são serializados e o saldo nunca fica negativo.

**Ordem de lock determinística contra deadlock.** Ao travar duas contas, os IDs são ordenados e o `SELECT` usa `ORDER BY id`. Transferências cruzadas (A→B e B→A) travam A antes de B nas duas, então uma espera a outra em vez de dar deadlock. Há um teste de integração que prova isso sob concorrência.

**Erro explícito em cada passo.** Em dinheiro não se engole erro. `if err != nil` na leitura, no insert e no commit garante que o sistema não deixa uma conta negativa por um erro silencioso.

**Defense in depth.** A regra "saldo não fica negativo" existe em três camadas: na entidade de domínio, no `CHECK (balance >= 0)` do banco, e no lock que serializa a concorrência.

**Notificação assíncrona e best-effort.** O evento de crédito vai para um *worker pool* com canal bufferizado (goroutines). Uma notificação lenta ou que falha **nunca** bloqueia nem desfaz o PIX — o dinheiro já foi. Buffer cheio derruba o evento com log, em vez de travar a requisição.

**Shutdown gracioso.** `SIGTERM` drena as conexões HTTP em andamento, esvazia a fila de notificações e fecha o pool antes de sair.

---

## O fluxo de um PIX

Mapeando o passo a passo (o código está em [`internal/pix/service.go`](internal/pix/service.go)):

1. **Entrada pelo gateway** — o gogate valida o JWT e repassa. O middleware [`auth`](internal/transport/http/middleware.go) reverifica a assinatura HS256.
2. **Idempotência (fast path)** — checa o `X-Idempotency-Key`. Se já foi processado, devolve a mesma resposta e para. A maioria dos duplicados (botão apertado duas vezes) nem toca em lock.
3. **Início da transação ACID** — `db.BeginTx(ctx, ...)` em READ COMMITTED.
4. **Row-level lock** — `SELECT ... FOR UPDATE` nas contas, em ordem determinística.
5. **Reserva da chave + regra de negócio** — insere a transação (reserva a chave; duplicado concorrente vira replay), confere o saldo, debita a origem e credita o destino.
6. **Commit e evento** — `tx.Commit()` e, em seguida, o evento assíncrono para o StreamPulse.

---

## Rodando

### Com Docker (stack completa)

```bash
make up          # sobe Postgres + LedgerGo (build automático)
# ...
make down        # derruba e limpa o volume
```

O serviço sobe em `http://localhost:8080` e roda as migrations sozinho no boot.

### Local (precisa de um Postgres acessível)

```bash
export LEDGERGO_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:5432/ledgergo?sslmode=disable"
export LEDGERGO_JWT_SECRET="dev-insecure-secret-change-me"
make run
```

Todas as variáveis estão em [`.env.example`](.env.example).

---

## API

Todas as rotas de negócio exigem `Authorization: Bearer <jwt>`. Gere um token de teste (simula o gogate emitindo):

```bash
TOKEN=$(make token)          # ou: go run ./cmd/mint-token -sub user-123
AUTH="Authorization: Bearer $TOKEN"
```

**Criar contas** (onboarding / conveniência de dev):

```bash
curl -s -X POST localhost:8080/api/accounts -H "$AUTH" \
  -H 'Content-Type: application/json' \
  -d '{"number":"0001","holder":"Alice","initial_balance_cents":10000}'

curl -s -X POST localhost:8080/api/accounts -H "$AUTH" \
  -H 'Content-Type: application/json' \
  -d '{"number":"0002","holder":"Bob","initial_balance_cents":0}'
```

**Fazer um PIX** — note o `amount_cents` (inteiro) e o header de idempotência:

```bash
curl -s -X POST localhost:8080/api/pix -H "$AUTH" \
  -H "X-Idempotency-Key: $(uuidgen)" \
  -H 'Content-Type: application/json' \
  -d '{"source_account_id":"<AID>","dest_account_id":"<BID>","amount_cents":2500,"description":"pix teste"}'
```

Resposta (`201 Created`):

```json
{
  "transaction_id": "dad5123c-...",
  "end_to_end_id": "E00000000202607011825cf00eb94973",
  "status": "COMPLETED",
  "amount_cents": 2500,
  "amount_formatted": "R$ 25,00",
  "replayed": false,
  "created_at": "2026-07-01T18:25:08Z"
}
```

Repita **com a mesma chave** → `200 OK`, header `Idempotent-Replayed: true` e `"replayed": true`. O saldo é debitado uma única vez.

**Consultar saldo:**

```bash
curl -s localhost:8080/api/accounts/<AID> -H "$AUTH"
```

### Códigos de status

| Situação                                  | HTTP | `code`                    |
|-------------------------------------------|------|---------------------------|
| PIX criado                                | 201  | —                         |
| Replay idempotente                        | 200  | —                         |
| Falta o `X-Idempotency-Key`               | 400  | `missing_idempotency_key` |
| Saldo insuficiente                        | 402  | `insufficient_funds`      |
| Conta inexistente                         | 404  | `account_not_found`       |
| Valor inválido / mesma conta origem-destino | 422 | `invalid_amount` / `same_account` |
| Mesma chave, payload diferente            | 409  | `idempotency_conflict`    |
| Token ausente/ inválido                   | 401  | `unauthorized`            |

`GET /healthz` (liveness) e `GET /readyz` (checa o banco) são públicos.

---

## Testes

```bash
make test              # unitários, com -race
make test-integration  # integração contra Postgres real, com -race
```

Os testes de integração só rodam quando `LEDGERGO_TEST_DATABASE_URL` aponta para um Postgres descartável. Eles provam as garantias que importam:

- **`ConcurrentOverdraft`** — 50 saques concorrentes numa conta que só cobre 10. O `FOR UPDATE` serializa: exatamente 10 passam, saldo final é 0, nunca negativo.
- **`ConcurrentIdempotency`** — 30 goroutines com a **mesma** chave. A constraint garante exatamente 1 débito; as outras 29 recebem replay da mesma transação.
- **`CrossingTransfersNoDeadlock`** — A→B e B→A concorrentes 40x. A ordem de lock evita deadlock e o dinheiro é conservado (a soma dos saldos não muda).

Os testes de unidade do caso de uso usam um repositório em memória que emula atomicidade (rollback descarta escritas) e serialização de linhas travadas, então rodam sem banco.

---

## Estrutura

```
cmd/
  ledgergo/          entrypoint do servidor (config, DB, migrations, HTTP, shutdown)
  mint-token/        utilitário: gera um JWT de teste
internal/
  money/             tipo Money (int64 centavos), aritmética com guarda de overflow
  domain/            entidades (Account, Transaction), regras e erros de domínio
  pix/               caso de uso: idempotência, lock, transferência ACID, evento
  config/            configuração via variáveis de ambiente
  platform/
    postgres/        repositório (FOR UPDATE, unique key), migrations embarcadas
    notifier/        dispatcher assíncrono + transportes Log e HTTP
  transport/
    http/            rotas (ServeMux 1.22), middleware (JWT, log, recover), handlers
proto/
  streampulse.proto  contrato gRPC do StreamPulse (transporte de produção)
deploy/
  Dockerfile         build multi-stage → binário estático distroless
  docker-compose.yml Postgres + LedgerGo
```

Arquitetura em camadas: o caso de uso (`pix`) depende só de interfaces (`Repository`, `Tx`, `Notifier`); Postgres e HTTP são detalhes que plugam nas bordas. Por isso o núcleo é testável sem banco e sem servidor.

---

## StreamPulse via gRPC

O padrão roda com transporte HTTP/log para ser executável sem `protoc`. Para produção, gere os stubs e troque o transporte — o caso de uso não muda, ele só enxerga `notifier.Transport`:

```bash
make proto    # requer protoc + protoc-gen-go + protoc-gen-go-grpc
```

O passo a passo completo (incluindo o `GRPCTransport`) está comentado em [`proto/streampulse.proto`](proto/streampulse.proto).

---

## Nota

O module path é `github.com/viitorveloso/ledgergo`. Se você quiser renomear para outro usuário, basta atualizar `go.mod` e rodar `go mod tidy`.

Stack: **Go 1.22**, PostgreSQL 16, `database/sql` + `lib/pq`. Dependências mínimas e sem `cgo`.

