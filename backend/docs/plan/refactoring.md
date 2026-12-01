# 重构方案

> 本文记录 ai_toubiao / BidWriter 的重构路线：现状体检、关键发现、分阶段方案，
> 以及 Phase 0（缺陷修复）的完成记录。
>
> 与 [roadmap.md](roadmap.md) 的分工：roadmap 是**产品**路线图（M1–M4 里程碑），
> 本文是**工程**路线图。两者会冲突时，以本文对"如何做"的描述为准。

---

## 1. 概述

### 1.1 出发点

这个项目的问题不是"代码写得烂"，而是**三份互相矛盾的事实来源同时存在**：

| 事实来源 | 位置 | 状态 |
|---|---|---|
| 代码 | `backend/services/`、`web/src/` | 实际运行的那份 |
| 工程契约 | `backend/AGENTS.md` | 自称"给 AI Agent 的硬规则"，但大面积过期 |
| 架构文档 | `backend/docs/` | 模板拷贝（占位符已替换为真实地址），且从未被构建 |

外加 4 套重叠的运行时拓扑（见 §5.2）和 2 个锁文件。新同事或 AI agent 按
`AGENTS.md` 干活会做错事。

### 1.2 目标

1. **止血** —— 修掉安全与正确性缺陷，让 CI 恢复可信
2. **契约归一** —— 把重复的横切关注点收敛进 `shared/pkg`，让"契约"从文档变成编译期可查
3. **仓库治理** —— 文档、构建、部署拓扑收敛到单一来源
4. **可选：单体化** —— 把 11 个 Go 服务合并成 1 个二进制、1 个进程

---

## 2. 现状体检

### 2.1 规模

| 维度 | 数值 |
|---|---|
| 后端 Go | 211 文件 / 26.8k 生产行 + 11.4k 测试行 |
| 前端 TS | 74 文件 / 12,421 行（src 10,675 + 测试 1,746） |
| 微服务 | 11 个独立 go.mod + 1 个 go.work |
| 数据表 | 29 张（`backend/migrations/`） |
| CI job | 11 个 |

### 2.2 测试与质量

| 项 | 数值 |
|---|---|
| 无测试文件的包 | **37 / 87（42%）** |
| 无测试的 `internal/middleware` 包 | **9 / 9** |
| 无测试的 `internal/config` 包 | **10 / 10** |
| 无测试的 `internal/model` 包 | **9 / 9** |
| `shared/pkg` 覆盖率 | 208%（而它本该替代的服务代码只有 21–83%） |

> 反差本身就是结论：**被抽出来复用的那层测得很好，本该被它替掉的那层一个没测。**

### 2.3 重复（Phase 1 的收益基线）

| 重复物 | 份数 | 备注 |
|---|---|---|
| `writeJSON` | 12 | 其中 router-svc 一个服务内就有 2 份 |
| `readJSON` | 8 | 8 份**逐字节相同** |
| `RequestID` 中间件 | 10 | 9 个 `internal/middleware` + api-gateway 自己一份 |
| `Recover` / `Logger` 中间件 | 8 / 9 | audit↔billing↔notify 三份 diff = 0 |
| `statusRecorder` | 5 | |
| `/healthz` `/readyz` handler | 8 | |
| panic 响应格式 | **3 种** | 纯文本 / text/plain 的 JSON / 缺 request_id |
| JWT 校验 | 3 | 2 处 jwt 库 + 1 处手写 HS256 |
| env 读取 helper | 18 | `getEnv` 5 份 + `env` 4 份 + `getEnvInt` 3 份 + … |
| 租户提取机制 | 3 种 | middleware×3 / `tenantCtxFromHeader` / 内联 `uuid.Parse` |
| `main.go` 样板 | 8 × ~50 行 | 共 867 非空行，其中 **54% 是逐字雷同** |
| store 模板 | 4 | project/document/knowledge/workflow 同构 |

### 2.4 依赖版本

**这一项是好的**，不需要处理：`chore(deps)` 已把 pgx v5.10.0 / chi v5.1.0 /
uuid v1.6.0 / crypto v0.51.0 对齐到全部 11 个服务，合并 go.mod 时没有版本冲突要解。

---

## 3. 关键发现

### 3.1 微服务边界是"名义上的"

服务在同一个 PG 上**直接读写彼此的表**：

```
projects         ← project-svc, workflow-svc
bid_jobs         ← audit-svc, workflow-svc
chapter_specs    ← audit-svc, doc-gen, workflow-svc
chapter_contents ← doc-gen, workflow-svc
audit_issues     ← audit-svc, doc-gen
chunks           ← doc-gen, knowledge-svc
tenants          ← api-gateway, billing-svc
```

这是典型的**分布式单体（distributed monolith）**：微服务边界的成本（网络跳转、
独立部署、独立伸缩）全部付了，隔离收益一分没拿到。

### 3.2 但单体化的增量成本比想象低

四个可验证的事实让合并远比"重写 11 个服务"便宜：

1. **API 契约已经是单命名空间** —— 每个服务已挂载 `/api/v1/<domain>` 前缀，
   网关透传原路径。单体 = 一个 mux 挂 N 个子路由，**前端零改动**
2. **服务间 HTTP 调用只有 8 处 / 5 条边** —— 集中在 `workflow-svc/internal/workers/clients.go`
3. **Redis 队列不跨服务边界** —— 每个服务自产自消，队列不是服务间契约
4. **依赖版本已统一** —— 合并 go.mod 只是求并集

> ⚠️ 但 Go 的 `internal` 可见性规则**按路径而非按模块**判定：即使合并成单模块，
> `services/document-svc/internal/service` 仍然只能被 `services/document-svc/` 下的代码导入。
> **合并模块并不会打开跨服务直调的通道** —— 这一点决定了 §5 的 M1 与 M2 是两件事。

### 3.3 项目自己的选型文档写过"单体"

```
docs/tech-selection.md:33      "推荐：单体 Go（Gin/Fiber）"
backend/docs/plan/v1-design.md:851   "单体起步 + 内部模块化 | 10 人以下团队避免过早拆分"
backend/docs/plan/roadmap.md:39      M1: "Go API（单体，不分服务）"
backend/docs/plan/roadmap.md:81      M2: "微服务拆分（10 个服务）"
```

M1 原本就是单体，M2 才拆成 10 个服务。所以回到单体**不是改主意，是回到自己写过的选型**。

### 3.4 契约漂移

`backend/AGENTS.md` 自称工程契约，但与现实大面积不符：

| AGENTS.md 声明 | 实际 |
|---|---|
| Next.js 14 | **Vite 5 + React 18 + react-router-dom 6** |
| `web/` 在 backend/ 下 | 在**仓库根**，与 backend/ 平级 |
| `desktop/`（Tauri 2）、`helm/` | **不存在** |
| sqlc + golang-migrate | **两者都没有**，裸 SQL + shell 脚本 |
| viper / gin | 未使用；chi + 纯 env |
| react-hook-form + zod + Radix UI | **三者都没装** |
| UUID v7 | 迁移里是 `gen_random_uuid()`（v4） |
| golangci-lint / prettier | **无配置**，CI 也不跑 |

### 3.5 整篇生成链路的跨容器路径问题

`workflow-svc` 原来把材料写到自己的 `/tmp/bid-<uuid>-/`，再把**路径**传给
`docgen-svc`。supervisor 单容器模式下两者共享 `/tmp`，能通；compose 模式下
两者是不同容器，**这个路径在 docgen-svc 那边根本不存在** —— 整篇生成在
compose 部署下是断的。e2e 也没覆盖这条链路（`full_bid_smoke.sh` 只跑到
`facts` 状态），所以一直没被发现。

修法不是挂共享卷（那会引入跨服务的文件系统耦合 + 清理责任），而是
**把材料内容内联传给 docgen-svc，由它落到自己进程内的临时目录**：

```
workflow-svc                              docgen-svc
  读 bid_materials (PG)                    POST /generate {materials:[{kind,text}]}
      │                                             │
      └──────────── 内联内容 ─────────────────────► 写自己的 /tmp
                                                    → ingest
```

好处是两个服务不再需要共享文件系统，两种部署形态都通。

### 3.6 前端 API 层是好的

`web/src/api/client.ts` 是单 axios 实例 + 单飞 401 刷新，全仓 `fetch` 用量为 0。
**问题在组件粒度和 DTO 契约，不在框架** —— 所以不换框架。

---

## 4. 重构路线

```
Phase 0 ──► Phase 1 ──► Phase 2 ──► Phase 3 ──► Phase 4 ──► Phase 5
 止血        契约归一     store      doc-gen     前端拆分     仓库治理
 已完成        2-3周      基类化      内核化       2周        1周
                                              （M1–M7 单体化并行推进）
```

### Phase 0 — 止血（已完成）

见 §6。

### Phase 1 — 契约归一（2–3 周）

在 `shared/pkg` 补四层，逐服务迁移。**这是 Phase 3/4 和单体化的前置** ——
直接合并会把 10 份 Config、9 条中间件链一起塞进一个二进制。

```
shared/pkg/httpx      WriteJSON / ReadJSON       → 消掉 12 + 8 份
shared/pkg/middleware RequestID / Recover / Logger / statusRecorder / CORS
                                                   → 消掉 10 + 8 + 9 + 5 份
shared/pkg/config     Load 基类 + MinIO/Upstream 结构 + env helper
                                                   → 消掉 18 个 helper、2 种方言
shared/pkg/server     main/run 模板                → 消掉 8×50 = 464 行样板
shared/pkg/auth       统一 JWT Claims + Verify    → 消掉 3 套实现
```

配套：DSN 变量名统一 `DB_DSN`、默认 DSN 只留一种、MinIO 字段名统一
（`MinIO*` vs `S3*` 二选一）、`Load()` 签名统一为 `(*Config, error)`。

> 顺序：先补 shared 包 → 让一个服务（建议 `template-svc`，最简单）全量迁入并跑绿
> → 其余服务逐个迁。**每个服务一次 PR，单个 PR ≤300 行改动。**

### Phase 2 — store 基类化（1–2 周）

4 个同构 store 抽到 `shared/pkg/store`：`ErrNotFound` / `ErrVersionConflict`
（**改成 sentinel 变量而非字符串**，现在 3 个服务用同名字符串，`errors.Is` 永不匹配）、
租户 guard、游标分页、limit clamp、软删除、`COALESCE` 部分更新。
同时统一 offset 与游标两种分页风格。

### Phase 3 — doc-gen 内核化（2 周）

按收益排序：

1. 抽 `core.NewPipeline(deps)` —— 删掉两份 `buildPipeline`（41 行几乎逐字相同）
2. `Store` 31 方法 → 按已有分区注释拆子接口；SQLite/PG 用 `dialect` 基类收敛
   （省 ~450 行）；补 PG 缺失的 `docgen_tasks` 表与 3 个 stub
3. `llm` 包：共享 HTTP 层 + **typed error**（`ErrRateLimited`/`ErrAuth`/`ErrMalformedResponse`）
   + 单一 `NewClient(cfg)` 工厂；重试器只重试可重试错误；补 `CostUSD` 计算
4. 抽 `internal/rules`（评分树遍历 / 字数统计 / 阈值常量）—— 消掉 learner/auditor/generator
   三处的重复规则；**字数统计统一成一套**（现在有 3 套实现）
5. 抽 `internal/procx`（超时 + 输出上限 + stderr 分离 + 禁 shell）
6. `Pipeline.Run` 拆 step helper + 显式 `StepPolicy{Fatal,BestEffort}` +
   **出错时返回 result 而非 nil**（现在错误路径会丢掉已采集的 StepResult）
7. `internal/core/` 补测试（当前 0 测试，8 个组件写 8 个 fake 即可覆盖编排逻辑）

### Phase 4 — 前端拆分（2 周）

| 动作 | 目标 |
|---|---|
| 抽 `RejectionReasonModal` | 从 `BidWorkspace.tsx` 减 229 行 |
| 抽 `WorkflowActions` + 状态→UI 查表 | 减 176 行，把 `bid.status` 字符串比较集中 |
| 拆 `WizardSteps.tsx` | `Step1Upload`/`MaterialCard`/`Step2Review` 独立；`KIND_CATALOG`/`KIND_FIELDS` 移到常量模块 |
| 拆 `LandingPage.tsx` | 16 个子组件移入 `components/landing/` |
| 错误处理统一到 `extractErrMsg` | 消除 8 处静默降级（后端返回嵌套 `{error:{message}}` 时被手写取值漏掉） |
| 补 `api/projects.ts` / `api/kb.ts`，注册接口移进 `api/auth.ts` | 恢复 API 层边界 |
| 合并重复 helper | `triggerDownload`×3 / `filenameFromDisposition`×2 / 密码强度×2 / **Logo×4** / 状态标签×2 |
| 修轮询配置 | `staleTime`（1–4s）目前**短于**轮询间隔（3–5s），必然触发 refetch 风暴 |
| 补 `api/client.ts` 测试 | 认证刷新拦截器零测试 |
| 抽 `useWorkspaceMutations` | 18 个 mutation hook 收进一层 |

### Phase 5 — 仓库治理（1 周）

+ **文档合并**：`backend/docs/` 56 文件并入根 `docs/`，删除 `backend/docs/.github/`
  （GitHub 不读子目录的 `.github/`）
+ **校准 `backend/AGENTS.md`**：改成与现实一致（Vite 而非 Next.js、chi 而非 gin、
  裸 SQL 而非 sqlc、Go 1.25、React Query + Zustand 的实际约定）
+ **删死代码**：`project-svc/internal/httpx`（0 引用）、doc-gen 的
  `SelectPrompt` + Thompson 采样（Prompt Bandit 整条链路是死的）、`taskq.NewServer`
  （`_ = srv` 建了丢弃）、`taskq.Stop`、`Enqueuer.Close`、`Illustrator.SetLog`、
  `themes/default.yaml`（无任何读取者）、前端的 `api/audit.ts`（整文件未引用）、
  `parseApi`、`HttpEventLogSource`、`Divider`、5 个 `Skeleton*`、`web/scripts/*.mjs`
+ **收敛 compose**：4 套 → 2 套（基础设施 + 全栈），修 `docker-compose.infra.yml`
  引用了两个**不存在**的脚本（`run_local.sh` / `smoke_e2e.sh`）
+ **统一锁文件**：删 `web/package-lock.json`，CI 全用 pnpm
+ **统一 CI 的 go 命令**：workspace 模式下 `./...` 不匹配，必须逐模块循环（见 §6.4）

---

## 5. 单体化路线（可选）

前置条件：Phase 1–4 完成。单模块化本身很便宜，难的是边界治理。

### 5.1 三种"单机"

| 含义 | 含义 | 完成度 |
|---|---|---|
| **A. 单机部署** | 一台机器跑全套，用户只看到一个入口 | **~85%** ✅ |
| **B. 单体化** | 合并成一个 Go 二进制、一个进程 | **~10%** ❌ |

A 已经做到：compose 起 pg + redis + 10 个 Go 服务 + web，只暴露 8080（网关）和
5173（web）；`scripts/start-stack.sh` 更是**单容器内跑 11 个进程**，一个 stop 信号全停。

### 5.2 待收敛的 4 套运行时拓扑

| 文件 | 内容 |
|---|---|
| `backend/docker-compose.yml` | 基础设施（pg/redis/minio/ollama/prom/grafana） |
| `backend/docker/docker-compose.yml` | 全栈 14 服务（CI/compose 实际用的） |
| `backend/docker/docker-compose.infra.yml` | pg/minio/redis（注释引用 2 个不存在的脚本） |
| `backend/scripts/start-stack.sh` | supervisor 脚本起 11 个宿主进程 |

### 5.3 步骤

| 步骤 | 内容 | 成本 | 风险 |
|---|---|---|---|
| M1 | 单模块：1 个 go.mod，删 26 个构建配置文件 | **0.5 天** | 极低 |
| **M2** | **单进程：1 个 main + 10 个 Mount，保留 localhost 跳转** | **3–5 天** | **低** ✅ |
| M3 | 身份从 header 改 ctx（18 处） | 1 天 | 低 |
| M4 | 单镜像 + compose 12 → 2 stanza | 1–2 天 | 低 |
| M5 | `internal/` 提升到模块根（可选，允许进程内直调） | 1.5–2 周 | 中 |
| M6 | model/storage 合并去重（可选） | 1 周 | 中 |
| M7 | 文档 + ADR（AGENTS.md 强制要求"先文档后代码"） | 2–3 天 | 低 |

**M2 就是"单机应用"的实质完成点**，而且 **0 搬迁、0 import 改动**：
保留 `services/<svc>/` 目录名，模块路径 `github.com/bidwriter` 让现有 import 路径
一字不变。M5/M6 是可选的 —— loopback HTTP 的开销在单机场景下可忽略，
而它换来的好处是**"合并进程"和"重构边界"解耦**：先合并进程（低风险、可回滚），
再按域逐步消除边界（高风险、需逐个评审）。

> ⚠️ M1 需要**重新生成 bench 基线**：`bench/baseline/baseline.txt` 按**包路径**做 key，
> 合并后 key 变，`bench-guard` 会把"全部新增 + 全部缺失"当成无回归。

### 5.4 合并的量化成本

| | 动作 | 文件搬迁 | import 重写 |
|---|---|---|---|
| M1+M2 | 单模块 + 单进程 | **0** | **0** |
| M5 | `internal/` 提升到模块根 | 199 | 303 行 / 109 文件 |

---

## 6. Phase 0 完成记录（2026-11-30）

### 6.1 修复的 11 项缺陷

| # | 缺陷 | 修法 | 回归测试 |
|---|---|---|---|
| 1 | 前端 `BidJob` 与后端 `model.Workflow` 契约不匹配（4 个字段后端不存在 → 进度条 NaN%） | 后端 `GET /bids` 加 LEFT JOIN 补齐展示字段（新增 `model.BidView`）；前端类型对齐 | 编译 + 全量测试 |
| 2 | `useHotkey` 两个分支条件相同 → 输入框内 Cmd+Z 撤销永远不触发 | 合并为一个条件；带 modifier 的组合键放行 | 改测试 → 先失败 → 再修 |
| 3 | RegisterPage 丢 refresh_token + `window.location.href` 整页跳转 | `extractAuthInfo` 带出 refresh_token（**LoginPage 同样在丢**）、改用 `navigate`、注册接口收进 `api/auth.ts` | 新增 `api/auth.test.ts` |
| 4 | docgen-svc 任意路径写 + 任意目录读 | 新增 `internal/safepath`（用 `filepath.Rel` 判包含，挡住 `..` 和 `/tmpfoo` 式绕过）；写根/读根分离 | 6 个新测试 |
| 5 | audit-svc 的 SQL 无 tenant_id 过滤（0/6） | 6/6 条查询加过滤；补租户中间件 + handler 守卫；`context.Background()` → `context.WithoutCancel` | 3 个 401 用例 |
| 6 | 4 个服务 go.mod 缺 `shared` 的 require/replace | 补齐声明 | 与其余 7 个服务对齐 |
| 7 | knowledge-svc 的 request-id 恒为空（key 类型不匹配） | 4 个服务统一用 `logger.WithRequest` | 新增往返测试 |
| 8 | project-svc 漏挂 `middleware.Recover` | 补上（该包原本没有这个函数） | 新增测试 |
| 9 | router-svc 手写 HS256 验签（无 nbf 校验、缺 exp 即视为永不过期） | 换成 `golang-jwt/jwt/v5`（与另两个服务同版本 v5.2.1） | 新增 7 个 JWT 测试（原本零测试） |
| 10 | 渲染器 stderr 并入 stdout → matplotlib 警告污染 PNG | stdout/stderr 分离；`%s` 拼接改 `%q` | — |
| 11 | 章节生成失败时把原始 error 写进客户交付的 .docx | 占位符不再带错误文本，错误只进日志（带 chapter_id） | 断言不含 key/URL/状态码 |

### 6.2 顺带修掉的既有阻断

仓库在 Phase 0 之前**根本编译不过**，CI 也是红的：

| 文件 | 问题 |
|---|---|
| `document-svc/internal/model/document.go` | 上次提交把 `DarkBidWarning` 插进了 `ParseResult` 结构体**内部**，结构体被劈成两半 |
| `workflow-svc/internal/workers/fact_filling_test.go` | 两个测试文件被拼接，出现两个 `package workers` |
| `web/src/pages/bids/MaterialPanel.tsx` | `DarkBidPanel` import 了却从未渲染（组件文档明说要嵌在这里） |
| `web/src/lib/darkBid.test.ts` | 断言写错（期望顺序反了，且没考虑相邻匹配会合并） |
| `.github/workflows/ci.yml` | `go vet ./...` 在 workspace 模式下必然失败 |
| `workflow-svc` → `docgen-svc` | 整篇生成传的是**目录路径**，compose 多容器下该路径在对端不存在 → 改为内联传材料内容（见 §3.5） |

### 6.3 验证

```
后端  12 个模块 go vet + go test 全绿（用 CI 的确切命令复跑）
前端  tsc 无错误 + 131 个测试通过（18 个文件）
```

### 6.4 CI 的 go 命令必须逐模块循环

`backend/` 本身不是 `go.work` 的 main module，Go 会把 `./...` 解析成
"directory prefix . does not contain modules listed in go.work" 并直接失败：

```yaml
run: |
  for d in $(go list -m -f '{{.Dir}}'); do
    (cd "$d" && go vet ./...) || exit 1
  done
```

---

## 7. 未决事项

| # | 事项 | 影响 | 处理建议 |
|---|---|---|---|
| 1 | `web/pnpm-lock.yaml` 与 package.json 不同步（缺 `@dnd-kit/*`、`dompurify`、`mammoth`、`marked`、`xlsx`、`pdfjs-dist`） | CI 的 `pnpm install --frozen-lockfile` 大概率失败 | 用 **pnpm 9**（CI 的版本）重新生成 |
| 2 | 各模块 go.sum 不完整，脱离 go.work 均构建失败 | 单模块独立构建不可用 | 12 个模块跑 `go mod tidy` |
| 3 | 110 个文件末尾缺换行（go1.25 的 gofmt 会报） | 噪声 | 单独一个 PR 做格式化，别混进功能改动 |
| 4 | `backend/docs/` 从未被构建（占位符已替换，但两个 mkdocs 站并存） | 文档站与实现脱节 | Phase 5 统一 |
| 5 | ~~compose 模式下 workflow-svc 未挂卷~~ | —— | 已解决：改为内联传材料内容，两个服务不再需要共享文件系统（§3.5） |

---

## 8. 明确不做的事

+ ❌ **不合并微服务**（除非走 §5 的 M1–M7）。11 个服务边界与 ADR 记录一致，
  重构的是"服务之间共享什么"
+ ❌ **不引入 ORM 或 sqlc**。裸 SQL + pgx 是当前事实，引入 sqlc 会一次性改动 84 条语句
+ ❌ **不换前端框架**。见 §3.6
+ ❌ **不重写 doc-gen**。它有清晰的分层（D1 内核/入口分离是好设计）
+ ❌ **不在 Phase 1 之前动 CI 门禁**。`golangci-lint` 要等 shared 收拢后再加，
  否则会一次性爆出几百条噪音

---

## 相关文档

+ [路线图](roadmap.md) —— 产品里程碑 M1–M4
+ [架构总览](../architecture/overview.md)
+ [模块拆解](../architecture/modules.md)
+ [ADR-0001 多租户](../decisions/0001-multi-tenant.md) —— 租户隔离的强制要求
+ [ADR-0008 文档存储](../decisions/0008-document-storage-backend.md) —— 单机 MinIO 要求

---

最后更新：2026-11-30
