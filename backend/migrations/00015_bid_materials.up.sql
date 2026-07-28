-- +goose Up
-- +goose StatementBegin

-- ============================================================================
-- 00015: 多类别标书材料 (bid_materials)
-- 标书编制前期的 5 类原始材料：
--   boq          — 工程量清单 (Bill of Quantities)
--   contract     — 合同条款 (Contract Terms)
--   spec         — 技术规范 (Technical Specifications)
--   feasibility  — 可行性研究报告 (Feasibility Study Report)
--   tender       — 招标文件 (Tender Document / RFP，4 步向导的主入口)
--
-- 每条材料独立存储（可重复上传同一类）；bid_jobs.parse_result 仍然保留
-- "跨类别汇总"的聚合结果（向后兼容）。前端按类别分块展示与编辑。
-- ============================================================================

CREATE TABLE bid_materials (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    bid_job_id      UUID NOT NULL REFERENCES bid_jobs(id) ON DELETE CASCADE,

    -- 材料类别（5 类 + other 兜底）
    kind            TEXT NOT NULL DEFAULT 'tender'
                       CHECK (kind IN ('boq','contract','spec','feasibility','tender','other')),

    -- 来源类型：text = 用户粘贴；file = 直接上传文件（不经过 document-svc）
    source_type     TEXT NOT NULL DEFAULT 'text'
                       CHECK (source_type IN ('text','file')),

    -- 文本内容（最长 ~16 MB；超过则提示用户改用 document-svc 上传 PDF/DOCX）
    content_text    TEXT NOT NULL DEFAULT '',

    -- 文件元数据（source_type='file' 时填写）
    file_name       TEXT,
    file_mime       TEXT,
    file_size       BIGINT,
    file_hash       CHAR(64),

    -- 上传者（来自 X-User-ID）
    uploaded_by     UUID REFERENCES users(id),

    -- 备注（用户对这条材料的描述/提示，例如"补遗 02，主要看 3.2 节评分"）
    note            TEXT NOT NULL DEFAULT '',

    -- 状态
    status          TEXT NOT NULL DEFAULT 'ready'
                       CHECK (status IN ('ready','parsing','parsed','failed')),

    -- 软删除
    deleted_at      TIMESTAMPTZ,

    -- 乐观锁
    version         INT NOT NULL DEFAULT 1,

    -- 时间戳
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_bid_materials_bid              ON bid_materials(bid_job_id) WHERE deleted_at IS NULL;
CREATE INDEX idx_bid_materials_bid_kind         ON bid_materials(bid_job_id, kind) WHERE deleted_at IS NULL;
CREATE INDEX idx_bid_materials_tenant           ON bid_materials(tenant_id) WHERE deleted_at IS NULL;

CREATE INDEX idx_bid_materials_uploaded_by    ON bid_materials(uploaded_by) WHERE deleted_at IS NULL;

-- 触发器
CREATE TRIGGER trg_bid_materials_updated
    BEFORE UPDATE ON bid_materials
    FOR EACH ROW EXECUTE FUNCTION touch_updated_at();

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TRIGGER IF EXISTS trg_bid_materials_updated ON bid_materials;
DROP INDEX IF EXISTS idx_bid_materials_tenant;
DROP INDEX IF EXISTS idx_bid_materials_bid_kind;
DROP INDEX IF EXISTS idx_bid_materials_bid;
DROP TABLE IF EXISTS bid_materials;

-- +goose StatementEnd
