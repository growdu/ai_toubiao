import api from './client'

export interface DocgenChapter {
  title: string
  content: string
  level?: number
  sort_order?: number
}

export interface DocgenRenderRequest {
  title?: string
  format?: string
  chapters: DocgenChapter[]
}

export interface DocgenRenderResult {
  download_url: string
  task_id: string
  chapters: number
  figures: number
}

export interface DocgenLearnRequest {
  chapters: Array<{
    title: string
    content: string
    word_count?: number
  }>
  industry?: string
  rfp_type?: string
  label?: string
}

export interface BidPattern {
  id: string
  industry: string
  rfp_type: string
  outline_template: string
  quality_score: number
  label: string
}

/**
 * 全文生成请求：触发 docgen-svc 的端到端 Pipeline
 * （ingest → analyze → plan → generate → illustrate → audit → assemble）。
 *
 * 入参与 POST /api/v1/docgen/generate 一一对应：
 *   - material_dir 必填，docgen-svc 在该目录读 RFP + 投标材料
 *   - rfp_path 可选，单文件 RFP 时传
 *   - out_path 可选，自定义输出 .docx 路径
 *   - 其余字段控制 Pipeline 行为
 */
export interface DocgenGenerateRequest {
  material_dir: string
  rfp_path?: string
  out_path?: string
  no_illustrate?: boolean
  no_audit?: boolean
  /** 并发章节数；默认 10 */
  concurrency?: number
  /** 字数预算；默认 60000 */
  budget?: number
}

export interface DocgenGenerateResult {
  task_id: string
  status: string
}

/**
 * /api/v1/docgen/tasks/:id 响应结构。ResultJSON 在
 * 服务端会被脱掉（太大），需要时客户端调 /assemble 拿。
 */
export interface DocgenTaskStatus {
  id: string
  status: 'pending' | 'running' | 'done' | 'failed'
  output_path?: string
  issues?: number
  error?: string
  started_at: string
  finished_at?: string
}

export const docgenApi = {
  /** Render chapters into a rich .docx (mermaid + chart rendering, title page). */
  render: (data: DocgenRenderRequest) =>
    api.post<DocgenRenderResult>('/docgen/render', data),

  /**
   * 触发 docgen-svc 端到端生成任务。后端把任务记录到 SQLite 的
   * docgen_tasks 表，并（配置 REDIS_ADDR 时）通过 Asynq 派发；
   * 未配置 Redis 时退化为 in-process goroutine（dev 模式）。
   * 返回 task_id，调用方应轮询 getTaskStatus 直到 status==done|failed。
   */
  generate: (data: DocgenGenerateRequest) =>
    api.post<DocgenGenerateResult>('/docgen/generate', data),

  /** 轮询任务状态。客户端应每 3-5 秒调一次直到终态。 */
  getTaskStatus: (taskId: string) =>
    api.get<DocgenTaskStatus>(`/docgen/tasks/${taskId}`),

  /** Download a rendered document by task ID. */
  download: async (taskId: string): Promise<{ blob: Blob; filename: string }> => {
    const res = await api.get<Blob>(`/docgen/download/${taskId}`, { responseType: 'blob' })
    const cd = res.headers['content-disposition'] as string | undefined
    const m = cd?.match(/filename\*?=(?:UTF-8'')?"?([^";]+)"?/i)
    const filename = m ? decodeURIComponent(m[1]) : `document_${taskId}.docx`
    return { blob: res.data, filename }
  },

  /** Submit a completed bid for pattern extraction + Bandit update. */
  learn: (data: DocgenLearnRequest) =>
    api.post<{ status: string; quality_score: number; pattern_id: string }>('/docgen/learn', data),

  /** Retrieve historical bid patterns for outline reference. */
  patterns: (params?: { industry?: string; rfp_type?: string; top_k?: number }) =>
    api.get<{ patterns: BidPattern[]; count: number }>('/docgen/patterns', { params }),
}
