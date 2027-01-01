# AGENTS.md

Instructions for coding agents working on the Arkeep source. Humans: read
[CONTRIBUTING.md](CONTRIBUTING.md), which this file summarises. To operate an
Arkeep server with an AI agent instead, see [docs/ai-agents.md](docs/ai-agents.md).

## Layout

- `server/`: Go server (REST API under `/api/v1` with chi, gRPC for agents, GORM, migrations, scheduler). The GUI is embedded at build time from `server/cmd/server/dist`.
- `agent/`: Go agent. Runs restic and rclone, embedded from `agent/internal/restic/bin/` (downloaded, not committed).
- `shared/`: Go code used by both, including the gRPC protocol in `shared/proto/`.
- `gui/`: Vue 3, TypeScript, Vite, Tailwind CSS v4, shadcn-vue, vue-i18n.
- `docs/adr/`: Architecture Decision Records. Read the ones that touch your change before writing code.
- Three Go modules joined by `go.work`. Go follows the `toolchain` in `go.work`, Node follows `.nvmrc`, pnpm follows `packageManager` in `gui/package.json`.

## Build, test, lint

`Taskfile.yml` holds the commands; without `task`, run them by hand:

- Embedded binaries for the agent: `cd agent && go run ./scripts/download_deps.go`.
- Tests, per module, as CI runs them: `cd shared && go test -race -count=1 ./...`, then the same in `server` and `agent`.
- Lint, per module (golangci-lint v2.14.0, the CI version): `cd server && golangci-lint run ./...`, then `shared` and `agent`. Run `gofmt` on what you change.
- GUI: `cd gui && pnpm install --frozen-lockfile && pnpm build && pnpm test` (`pnpm build` runs `vue-tsc`).
- Server with the GUI embedded: `pnpm build` in `gui`, copy `gui/dist/.` to `server/cmd/server/dist`, then `go build ./cmd/server` in `server`. Do not commit the copied files.
- Run locally: `task run:server`, `task run:gui` and `task run:agent` (see their environment in `Taskfile.yml`).

## Rules that are easy to miss

- Migrations: `server/internal/db/migrations/NNNNNN_name.up.sql` and `.down.sql`, both required, numbered after the highest one. A change that differs between SQLite and PostgreSQL (for example a `CHECK` constraint) goes in the `sqlite/` and `postgres/` folders. SQLite migrations run without a wrapping transaction: follow CONTRIBUTING.md for table rebuilds, and add a test to `server/internal/db/migrations_test.go` for anything that moves data.
- Protobuf: generated code in `shared/proto/` is committed. Regenerate only with the protoc version CI pins (29.3) and the `protoc-gen-go` versions in `tools/go.mod`. Prefer a JSON payload field over a proto change.
- Security: hooks and command sources run commands on agents and are admin-only (ADR 0009). Credentials are encrypted at rest (`db.EncryptedString`, ADR 0007) and never returned by the API. Destination environment variables pass through a fixed allowlist (`agent/internal/restic/env.go`).
- API: responses are `{"data": ...}`, errors `{"error": {"message", "code"}}` (`server/internal/api/response.go`). Request bodies are decoded strictly. The user role is read-only; writes are admin-only at the router. API tokens have a scope, read, operate or write (ADR 0030): a new non-GET route needs write unless it is added to `apiTokenOperateRoutes`.
- Docs for AI agents: `/llms.txt` and `/api/v1/openapi.json` are served from the files in `server/internal/api/agentdocs/`. When you add or change an endpoint they describe, update both; `agentdocs_test.go` fails if they name a route that does not exist or the OpenAPI fields differ from the handlers' JSON.
- Go conventions: `uuid.NewV7()` for new IDs, no `gorm.Preload`, no soft delete on new models, lowercase error strings, table-driven tests with the standard `testing` package. Server tests get a database from `dbtest.New(t)`.
- GUI conventions: `<script setup>` only, typed code, `api<T>()` from `services/api.ts` for HTTP, forms with vee-validate `useField()` and zod, Tailwind utility classes only. Every user-facing string goes through `t()`, with the key added to both `gui/src/i18n/locales/en.ts` and `zh-CN.ts` (ADR 0029). Tests sit next to the component (`Foo.test.ts`) and mount with `mountPage` from `src/test/mount.ts`.
- Commits follow Conventional Commits (`feat:`, `fix:`, `docs:`, ...). Pull requests target `develop` and use the template in `.github/pull_request_template.md`. A change that sets or reverses an architectural rule comes with a new ADR from `docs/adr/template.md`.
- Comments and docs are in English.
