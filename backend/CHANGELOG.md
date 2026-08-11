# Changelog

All notable changes to BidWriter will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]


## [Unreleased — current] (additions over last set of PRs)

### Added
- **fact_filling worker** (`workflow-svc`): new Asynq task `workflow:fact_fill` on
  queue `facts` that runs between `outlining` and `generating`. Calls
  router-svc to extract structured facts (issuer, deadline, budget,
  starred clauses, requirements, dark-bid flags) and writes them back to
  `bid_jobs.parse_result.facts`. Falls back to a regex extractor if the
  router is unreachable so the pipeline never blocks. Includes
  `fact_filling_test.go` covering `extractJSON`, `flattenText`,
  `extractViaRegex`, and the EnqueueFactFill payload round-trip.
- **Dark-bid pre-audit detection** (`document-svc/internal/darkbid`): a
  standalone, dependency-free package with 12 red-flag phrases. The
  parser now surfaces `parse_result.dark_bid_warnings` immediately,
  fulfilling FR-3.1-F. The audit-svc dark-bid rule now reads the same
  list via `sharedDarkBidPhrases()` — single source of truth, enforced
  by `tools/lint-dark-bid-vocab.sh`.
- **CI**: new `go-test` and `web-test` jobs run on every PR. `go-test`
  brings up a PG + Redis service container; `web-test` runs `pnpm test`
  plus `tsc --noEmit`. Both feed into the existing `ci-success`
  aggregator. A new `bench-guard` job runs the perf regression check
  (no-op until a baseline is committed under `backend/bench/baseline/`).
- **E2E smoke** (`tests/e2e/full_bid_smoke.sh`): healthz → login →
  create project → create bid → transition to `outlining` → transition
  to `facts` (the new state). A new `e2e-smoke` CI job runs the
  script after `start-stack.sh` boots the 11-service stack.
- **Doc aggregation pages** (`docs/architecture/index.md`,
  `docs/plan/index.md`): they were previously dead links in
  `README.md` / `AGENTS.md`; the new pages point to the real source
  under `backend/docs/`.
- **`tools/lint-dark-bid-vocab.sh`**: lints the parser/audit-svc
  dark-bid phrase lists stay in sync. Returns 1 on drift.
- **Public API docs**: `docs/api-spec.md` now documents the new
  `facts` state, the proposed `GET /bids/{id}/facts` endpoint, the
  HIL approve/reject endpoints, and the `dark_bid_warnings` field.

### Changed
- **Local dev stack security**: `backend/docker-compose.yml` now binds
  Redis 6379 and MinIO 9000/9001 to `127.0.0.1` only. The SECURITY
  NOTE block has been rewritten to reflect the new defaults.
  `backend/scripts/start-stack.sh` defaults `REDIS_URL` to the new
  6379 host port and documents the 9100→9000 host mapping.
- **`Enqueuer` interface**: now exposes `EnqueueFactFill`. The
  `AsynqEnqueuer`, `noopEnqueuer`, and `fakeEnqueuer` in tests all
  implement it. `dispatchOnTransition` adds a `StateFacts` case so
  the new worker is enqueued automatically.

### Cleanup
- **`.gitignore`**: `backend/.run/pids/`, `backend/services/doc-gen/docgen.db`,
  and transient `bench/current.txt` / `*.err` are now ignored.
  The previously-tracked PID files were removed from the index with
  `git rm --cached`.

### Migration notes
- No schema migration. `bid_jobs.parse_result.facts` is a new optional
  JSONB key; existing rows simply lack it.
- Frontend callers reading `Bid.parse_result` should tolerate a missing
  `facts` key (treat as "not yet generated").
- Operators upgrading the dev stack: `docker compose down && docker
  compose up -d` to pick up the new port bindings. The legacy 0.0.0.0
  bindings are no longer used; remote access requires an SSH tunnel.

### Fixed
- **材料解析抽取为空**：4 步向导"审核解析结果"页报"AI 未抽取到结构化字段"。根因为链式配置/代码缺陷：① `workflow-svc` 的 `ROUTER_URL` 默认指向自身 (8083) 而非 router-svc (8085)，`callParserForKind` 请求打到自身返回 404；② router-svc 未加载 `configs/routes.yaml`（相对路径在 `backend/` 下找不到），回退全 mock 的 `DefaultRoutes`；③ `ANTHROPIC_API_KEY` 未从 `ANTHROPIC_AUTH_TOKEN` 映射，anthropic provider 未注册；④ `callParserForKind` 发送的 task `rfp_parse_<kind>` 与路由表精确项 `rfp_parse` 不匹配。修复：`material_handlers.go` task 改为 `rfp_parse`；`config.go` 默认 `ROUTER_URL` 改为 8085；`start-services.sh` 修正 `ROUTER_URL` 并补 `ROUTES_CONFIG_PATH` 与 `ANTHROPIC_API_KEY` 映射。
- **大纲生成失败**：`outline_generate` 路由 primary 为 deepseek、fallback 为 openai，在仅配置 anthropic 的环境下两者均未注册导致 502。修复：`routes.yaml` 为 `outline_generate` 追加 anthropic 作为末位 fallback（router 跳过未注册 provider 后落到 anthropic），保留 deepseek 优先的成本意图。

### Added
- Initial project setup
- Documentation structure (docs/ with mkdocs)
- GitHub Actions CI/CD
- GitHub Pages deployment
- AGENTS.md / CONTRIBUTING.md
- 7 ADR (Architecture Decision Records)
- BidWriter 框架设计文档
- **workflow-svc unit tests**: state machine (LinearPlan, CanTransition,
  Validate, StepForState, NextState), handler HTTP paths (create/get/list/
  transition/listSteps/listEvents) with fake backend + httptest, export
  contract (ooxmlBuilder zip validity, buildDocumentXML escape and heading
  clamping, defaultChapters, exportWordHandler, exportPDFHandler fallback,
  libreOfficeConverter Available semantics), and planner pure-function
  helpers (parseChapterOutline, defaultChapterOutline).
- **audit-svc unit tests**: per-rule compliance check coverage
  (expired certificate, repeated revenue, dark-bid, personnel spam),
  ChapterAuditor (empty/skipped/short content, dark-bid trigger),
  RejectionChecker (forbidden patterns, starred-clause suppression, nil
  content), CrossAuditor (duplicate detection, length guard) and
  similarStrings.
- **billing-svc unit tests**: service (GetCurrentBudget percent calc with
  limit=0 / limit>0 / spent=0 / 50% / store error propagation,
  SetBudget flows-through, GetTransactions limit normalization for 0 /
  negative / explicit) and api (envelope {data:...}, 401 on missing
  tenant, 400 on bad JSON, 500 on service error, 201 on add, query
  passthrough for ?limit=N).
- **notify-svc unit tests**: service (Send happy path with
  channel-dispatch seam, Send unknown channel + email/dingtalk/wecom
  "not implemented" all update log to failed, CreateLog error short-
  circuits, UpdateLog error logged not propagated, all 3 NotifyX
  "no enabled prefs" branches, preference CRUD pass-through) and api
  (send/preferences CRUD, multipart not required, 401/400/500 paths,
  healthz).
- **template-svc unit tests**: service (Upload happy path with
  IsDefault=true/false, ClearDefault failure rolls back storage,
  store.Create failure rolls back storage, storage.Put failure
  short-circuits; Download happy path + 3-tuple-on-error;
  Delete cleanup + storage.Delete-failure-swallowed; Update
  promotes-to-default clears defaults first) and api (list/get/
  update/delete 401+404+400+204+200 paths, multipart upload
  propagates name/kind/filename/size, no-file 400, download
  Content-Type + Content-Disposition headers, healthz).
- **project-svc unit tests**: auth.Verifier (round-trip, wrong secret,
  expired, malformed, bad tenant UUID, bad sub UUID, none-alg
  rejection, issuer/iat/exp claims) and api (full CRUD with real
  JWT middleware + auth.IssueToken; list returns {data,meta}, 400 on
  bad cursor, 401 without token, create 201 + owner_id from
  auth context + default currency CNY, validation 400, update 200
  / 409 version conflict / 404, delete 204 / 404, healthz 200).

### Changed
- **workflow-svc export**: extracted `DocBuilder` and `PDFConverter`
  interfaces so the default `ooxmlBuilder` can be swapped (e.g. for
  unioffice) and the LibreOffice path is testable. PDF endpoints now
  fall back to DOCX with an `X-Export-Fallback` warning header when
  soffice is unavailable, instead of silently returning a DOCX with a
  `.docx` extension. Added `LIBREOFFICE_BIN` env var + cmd wiring for
  binary override.
- **workflow-svc handlers**: introduced a consumer-defined
  `WorkflowBackend` interface (in `api/`) so handlers can be unit-tested
  with a fake without spinning up Postgres. `*store.Store` already
  satisfies it; `cmd/workflow-svc/main.go` wiring is unchanged.
- **billing-svc service + api**: declared `Store` interface in
  `service/` and `billingService` interface in `api/`; both let the
  layers be unit-tested with hand-rolled fakes. `*store.Store` and
  `*service.BillingService` still satisfy them; cmd wiring unchanged.
- **notify-svc service + api**: same pattern — `Store` interface in
  `service/`, `notifyService` interface in `api/`. Added a
  package-level `channelSenders` seam so tests can override the
  email/dingtalk/wecom dispatch without touching the real (unimplemented)
  senders. Fixed a latent nil-deref: `sendErr.Error()` was called even
  when the send succeeded; now guarded by an `errMsg == ""` check.
  Removed the unused `Handlers.Store` field; cmd/main.go updated.
- **template-svc service + api**: same pattern — `Store` interface in
  `service/`, `Service` interface in `api/`. Removed the unused
  `Handlers.Store` field; cmd/main.go updated.
- **project-svc api**: declared `ProjectStore` interface in `api/` so
  handlers can be unit-tested with a fake store. Auth (JWT) is exercised
  in tests via the real `auth.Verifier` + `auth.IssueToken` (HS256)
  against a fixed test secret — no live auth-svc needed.
- **API Gateway**: rewrote proxy route prefix from `/api/v1/workflows` to `/api/v1/bids` so the public surface matches the frontend `bidsApi`. Refreshed the package-level routing-table comment to reflect the actual proxy prefixes (`projects`, `documents`, `bids`) and explicitly note `knowledge` as not yet proxied. (api-gateway/cmd/api-gateway/main.go)
- **workflow-svc**: mounted export endpoints on the new `/api/v1/bids/{id}/...` mount, exposing `GET /export/word`, `GET /export/pdf`, and `POST /export` (with chapter payload). The first two accept an empty body and fill in default chapter stubs; PDF currently falls back to Word output pending a LibreOffice pipeline. (workflow-svc/internal/api/{handlers.go,export.go})
- **web ExportPage**: replaced `window.open(...)` (which silently dropped the JWT) with an axios `responseType: 'blob'` download driven by the existing auth interceptor. Added per-format loading state and inline error banner, plus a `download` filename parsed from `Content-Disposition` when present. (web/src/pages/bids/ExportPage.tsx, web/src/api/bids.ts)

## [0.1.0] - TBD

### Added
- Multi-tenant architecture (row-level tenant_id)
- API Gateway with JWT authentication
- Workflow Step01-06 state machine
- Multi-model AI router (OpenAI / Anthropic / DeepSeek / Ollama)
- 6 industry templates
- Consistency audit (normal mode)
- Word export (.docx)
- Real-time SSE progress
- Knowledge base (3 layers)

[Unreleased]: https://github.com/yourorg/bidwriter/compare/v0.1.0...HEAD