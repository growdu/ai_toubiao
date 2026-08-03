import { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import {
  bidsApi,
  materialsApi,
  parseApiV2,
  fullBidApi,
  BidMaterial,
  MaterialKind,
  MaterialSummary,
} from '../../api/bids'
import { docgenApi, DocgenTaskStatus } from '../../api/docgen'
import { BidStepper } from './BidStepper'
import { Button, TextArea, TextInput } from '../../components/ui'
import { toast } from '../../lib/toast'
import { extractErrMsg } from '../../lib/apiError'
import { extractFileText } from '../../lib/extractFileText'

// ============================================================================
// 4 步向导的步骤 1/2（bid.status === 'pending'/'parsing' 时由 BidWorkspaceWrapper
// 渲染）。
//
//   步骤1 — 上传材料：按 5 类材料（boq / contract / spec / feasibility / tender）
//           分别支持"粘贴文本"或"上传文件"，每类可重复添加多条；点击"开始
//           解析"调 /parse-materials，按类别分别调用 LLM 抽取结构化字段。
//   步骤2 — 审核编辑：按类别展示解析结果，支持字段级编辑；点击"确认并生成大纲"
//           把用户修正后的字段写入 bid_jobs.parse_result.parsed_by_kind，
//           并 transition → outlining。
//
// 步骤3/4 由 BidWorkspace 接管（生成章节 + 单章精修）。
// ============================================================================

const KIND_CATALOG: Array<{
  kind: MaterialKind
  label: string
  hint: string
  required: boolean
  emoji: string
  accent: string
  placeholder: string
  accept: string
}> = [
  {
    kind: 'tender',
    label: '招标文件',
    hint: '投标邀请书/公告/答疑文件，可重复上传多轮',
    required: true,
    emoji: '📄',
    accent: 'border-brand-300 bg-brand-50/50 dark:bg-brand-900/20',
    placeholder: '粘贴招标文件正文：项目名称、编号、招标人、投标截止时间、采购需求、技术参数、评分标准、资质要求等…',
    accept: '.txt,.md,.docx,.pdf',
  },
  {
    kind: 'spec',
    label: '技术规范',
    hint: '技术规格书/参数表/★号强制项',
    required: false,
    emoji: '🧪',
    accent: 'border-violet-300 bg-violet-50/50 dark:bg-violet-900/20',
    placeholder: '粘贴技术规范正文：适用范围、参数表、强制项、检测方法…',
    accept: '.txt,.md,.docx,.pdf',
  },
  {
    kind: 'boq',
    label: '工程量清单',
    hint: '清单/项目编码/合价（用于报价章节事实依据）',
    required: false,
    emoji: '🧮',
    accent: 'border-emerald-300 bg-emerald-50/50 dark:bg-emerald-900/20',
    placeholder: '粘贴工程量清单正文：项目编码、名称、单位、数量、单价、合价…',
    accept: '.txt,.md,.csv,.xlsx,.xls,.pdf',
  },
  {
    kind: 'contract',
    label: '合同条款',
    hint: '合同范本/历史合同（用于风险章节参考）',
    required: false,
    emoji: '📜',
    accent: 'border-amber-300 bg-amber-50/50 dark:bg-amber-900/20',
    placeholder: '粘贴合同条款正文：当事人、生效/到期日、金额、付款/交付/质保/违约/终止条款…',
    accept: '.txt,.md,.docx,.pdf',
  },
  {
    kind: 'feasibility',
    label: '可行性研究报告',
    hint: '可研/项目背景/方案对比（用于技术与方案章节）',
    required: false,
    emoji: '📊',
    accent: 'border-sky-300 bg-sky-50/50 dark:bg-sky-900/20',
    placeholder: '粘贴可研报告正文：项目背景、研究范围、备选方案、估算投资、结论…',
    accept: '.txt,.md,.docx,.pdf',
  },
  {
    kind: 'other',
    label: '其它参考资料',
    hint: '不归入以上 5 类的补充材料',
    required: false,
    emoji: '📎',
    accent: 'border-ink-200 bg-ink-50/50 dark:bg-ink-800/50',
    placeholder: '其它补充资料正文…',
    accept: '.txt,.md,.docx,.pdf,.csv,.xlsx,.xls',
  },
]

const REQUIRED_KINDS: MaterialKind[] = KIND_CATALOG.filter(k => k.required).map(k => k.kind)

// 每类别在步骤2展示的字段（用于审核编辑）
const KIND_FIELDS: Record<MaterialKind, { key: string; label: string; type: 'text' | 'list' }[]> = {
  tender: [
    { key: 'project_name', label: '项目名称', type: 'text' },
    { key: 'bid_no', label: '招标编号', type: 'text' },
    { key: 'industry', label: '行业', type: 'text' },
    { key: 'rfp_type', label: '招标类型', type: 'text' },
    { key: 'issuer', label: '招标人', type: 'text' },
    { key: 'deadline', label: '投标截止', type: 'text' },
    { key: 'budget', label: '预算金额', type: 'text' },
    { key: 'overview', label: '项目概述', type: 'text' },
    { key: 'requirements', label: '采购需求', type: 'list' },
    { key: 'technical_specs', label: '技术参数', type: 'list' },
    { key: 'scoring_criteria', label: '评分标准', type: 'list' },
    { key: 'qualifications', label: '资质要求', type: 'list' },
  ],
  boq: [
    { key: 'title', label: '清单标题', type: 'text' },
    { key: 'currency', label: '币种', type: 'text' },
    { key: 'total_amount', label: '合计金额', type: 'text' },
    { key: 'summary', label: '摘要', type: 'text' },
    { key: 'items', label: '清单条目（每行：编码 名称 单位 数量 单价 合价）', type: 'list' },
  ],
  contract: [
    { key: 'title', label: '合同名称', type: 'text' },
    { key: 'effective_date', label: '生效日期', type: 'text' },
    { key: 'expiry_date', label: '到期日期', type: 'text' },
    { key: 'value', label: '合同金额', type: 'text' },
    { key: 'payment_terms', label: '付款条款', type: 'text' },
    { key: 'delivery_terms', label: '交付条款', type: 'text' },
    { key: 'warranty_terms', label: '质保条款', type: 'text' },
    { key: 'penalty_terms', label: '违约条款', type: 'text' },
    { key: 'termination', label: '终止条款', type: 'text' },
    { key: 'key_clauses', label: '关键条款', type: 'list' },
  ],
  spec: [
    { key: 'title', label: '规范名称', type: 'text' },
    { key: 'version', label: '版本号', type: 'text' },
    { key: 'scope', label: '适用范围', type: 'text' },
    { key: 'test_methods', label: '检测方法', type: 'text' },
    { key: 'mandatory_items', label: '★号强制项', type: 'list' },
    { key: 'parameters', label: '参数表（每行：参数=值 [mandatory]）', type: 'list' },
  ],
  feasibility: [
    { key: 'title', label: '报告标题', type: 'text' },
    { key: 'project_background', label: '项目背景', type: 'text' },
    { key: 'scope', label: '研究范围', type: 'text' },
    { key: 'recommended', label: '推荐方案', type: 'text' },
    { key: 'estimated_investment', label: '估算总投资', type: 'text' },
    { key: 'conclusion', label: '结论', type: 'text' },
    { key: 'alternatives', label: '备选方案（每行：方案名 / 简介 / 估算成本）', type: 'list' },
  ],
  other: [
    { key: 'title', label: '资料标题', type: 'text' },
    { key: 'summary', label: '摘要', type: 'text' },
    { key: 'key_points', label: '要点', type: 'list' },
  ],
}

interface DraftMaterial {
  kind: MaterialKind
  text: string
  fileName: string | null
}

const arrayToText = (arr?: any[]): string => (arr || []).join('\n')
const textToArray = (t: string): string[] => t.split('\n').map(s => s.trim()).filter(Boolean)

export function WizardSteps({ bidId }: { bidId: string }) {
  const queryClient = useQueryClient()
  const [step, setStep] = useState<0 | 1>(0)

  // ----- 已保存材料（按 bid_id 拉取）-----
  const materialsQuery = useQuery({
    queryKey: ['materials', bidId],
    queryFn: () => materialsApi.list(bidId),
  })
  const summaryQuery = useQuery({
    queryKey: ['materials-summary', bidId],
    queryFn: () => materialsApi.summary(bidId),
  })

  const materials: BidMaterial[] = materialsQuery.data?.data?.data ?? []
  const summary: MaterialSummary = summaryQuery.data?.data?.data ?? {
    total: 0,
    by_kind: { tender: { count: 0, total_chars: 0 }, boq: { count: 0, total_chars: 0 }, contract: { count: 0, total_chars: 0 }, spec: { count: 0, total_chars: 0 }, feasibility: { count: 0, total_chars: 0 }, other: { count: 0, total_chars: 0 } },
  }

  // ----- 草稿（未保存的输入）-----
  const [drafts, setDrafts] = useState<Record<MaterialKind, DraftMaterial[]>>(() => {
    const init = {} as Record<MaterialKind, DraftMaterial[]>
    KIND_CATALOG.forEach(k => { init[k.kind] = [] })
    return init
  })

  const requiredPresent = (kind: MaterialKind) => {
    const saved = summary.by_kind[kind]?.count ?? 0
    const draftHas = (drafts[kind] || []).some(d => d.text.trim().length > 0)
    return saved > 0 || draftHas
  }
  const allRequiredPresent = REQUIRED_KINDS.every(requiredPresent)

  // ----- 解析结果（步骤2）-----
  const parseQuery = useQuery({
    queryKey: ['parse-v2', bidId],
    queryFn: () => parseApiV2.get(bidId),
  })
  const initialParsed = parseQuery.data?.data?.data?.parsed_by_kind
  const initialParsedTender = parseQuery.data?.data?.data?.parsed
  const [editedByKind, setEditedByKind] = useState<Record<MaterialKind, any>>(() => {
    const init = {} as Record<MaterialKind, any>
    KIND_CATALOG.forEach(k => { init[k.kind] = {} })
    return init
  })

  // 进入页面时，如果服务端已有解析结果，跳到步骤2
  useEffect(() => {
    if (initialParsed && Object.keys(initialParsed).length > 0 && step === 0) {
      setEditedByKind(prev => {
        const next = { ...prev }
        KIND_CATALOG.forEach(k => {
          if (initialParsed[k.kind] && Object.keys(initialParsed[k.kind]).length > 0) {
            next[k.kind] = initialParsed[k.kind]
          }
        })
        return next
      })
      // 只有当所有必填材料都已上传才跳过步骤1
      const tenderParsed = initialParsed.tender && Object.keys(initialParsed.tender).length > 0
      if (tenderParsed) setStep(1)
    } else if (initialParsedTender && Object.keys(initialParsedTender).length > 0 && step === 0) {
      // 旧版单段解析结果兜底
      setEditedByKind(prev => ({ ...prev, tender: initialParsedTender }))
      setStep(1)
    }
  }, [initialParsed, initialParsedTender, step])

  // ----- Mutations -----

  // 上传草稿材料（按 kind 一次性提交多条）
  const uploadMutation = useMutation({
    mutationFn: async (kind: MaterialKind) => {
      const draftsToSend = (drafts[kind] || []).filter(d => d.text.trim().length > 0)
      const results = []
      for (const d of draftsToSend) {
        const res = await materialsApi.create(bidId, {
          kind,
          source_type: d.fileName ? 'file' : 'text',
          content_text: d.text,
          file_name: d.fileName ?? undefined,
        })
        results.push(res.data.data)
      }
      return { kind, results }
    },
    onSuccess: ({ kind }) => {
      toast.success(`${KIND_CATALOG.find(k => k.kind === kind)?.label}已保存`)
      queryClient.invalidateQueries({ queryKey: ['materials', bidId] })
      queryClient.invalidateQueries({ queryKey: ['materials-summary', bidId] })
      // 清空该 kind 的草稿
      setDrafts(prev => ({ ...prev, [kind]: [] }))
    },
    onError: (err: any) => toast.error('保存失败', extractErrMsg(err)),
  })

  // 删除已保存材料
  const deleteMutation = useMutation({
    mutationFn: (materialId: string) => materialsApi.delete(bidId, materialId),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['materials', bidId] })
      queryClient.invalidateQueries({ queryKey: ['materials-summary', bidId] })
    },
    onError: (err: any) => toast.error('删除失败', extractErrMsg(err)),
  })

  // 解析所有材料
  const parseMutation = useMutation({
    mutationFn: async () => {
      // 先把未保存的草稿全部上传
      for (const kind of KIND_CATALOG.map(k => k.kind)) {
        const draftsToSend = (drafts[kind] || []).filter(d => d.text.trim().length > 0)
        for (const d of draftsToSend) {
          await materialsApi.create(bidId, {
            kind,
            source_type: d.fileName ? 'file' : 'text',
            content_text: d.text,
            file_name: d.fileName ?? undefined,
          })
        }
      }
      queryClient.invalidateQueries({ queryKey: ['materials', bidId] })
      queryClient.invalidateQueries({ queryKey: ['materials-summary', bidId] })
      // 清空所有草稿
      setDrafts(() => {
        const init = {} as Record<MaterialKind, DraftMaterial[]>
        KIND_CATALOG.forEach(k => { init[k.kind] = [] })
        return init
      })
      return parseApiV2.parse(bidId)
    },
    onSuccess: (res) => {
      const parsedByKind = res.data.data.parsed_by_kind || {}
      setEditedByKind(() => {
        const next = {} as Record<MaterialKind, any>
        KIND_CATALOG.forEach(k => {
          next[k.kind] = parsedByKind[k.kind] || {}
        })
        return next
      })
      queryClient.invalidateQueries({ queryKey: ['parse-v2', bidId] })
      setStep(1)
      toast.success('解析完成', '请审核解析结果')
    },
    onError: (err: any) => toast.error('解析失败', extractErrMsg(err)),
  })

  // 保存草稿（步骤2 暂存）
  const saveMutation = useMutation({
    mutationFn: () => {
      const parsedByKind = editedByKind
      const tenderText = JSON.stringify(editedByKind.tender || {})
      return parseApiV2.update(bidId, {
        material_text: tenderText,
        parsed: editedByKind.tender || {},
        parsed_by_kind: parsedByKind,
      })
    },
    onSuccess: () => toast.success('草稿已保存'),
    onError: (err: any) => toast.error('保存失败', extractErrMsg(err)),
  })

  // 确认 → 推进到 outlining
  const proceedMutation = useMutation({
    mutationFn: async () => {
      const parsedByKind = editedByKind
      const tenderText = JSON.stringify(editedByKind.tender || {})
      await parseApiV2.update(bidId, {
        material_text: tenderText,
        parsed: editedByKind.tender || {},
        parsed_by_kind: parsedByKind,
      })
      return bidsApi.transition(bidId, 'outlining')
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['bid', bidId] })
      toast.success('已开始生成大纲', '即将进入工作区…')
    },
    onError: (err: any) => toast.error('推进失败', extractErrMsg(err)),
  })

  // 备选路径：一键生成完整标书。绕过"大纲 → 逐章"流程，直接把已上传
  // 材料交给 docgen-svc 跑端到端 Pipeline，完成后给出 .docx 下载。
  // 拿到 task_id 后每 4 秒轮询一次，最多 30 分钟。
  const [fullBidTaskId, setFullBidTaskId] = useState<string | null>(null)
  const fullBidMutation = useMutation({
    mutationFn: async () => {
      await parseApiV2.update(bidId, {
        material_text: JSON.stringify(editedByKind.tender || {}),
        parsed: editedByKind.tender || {},
        parsed_by_kind: editedByKind,
      })
      const res = await fullBidApi.generate(bidId)
      return res.data.data
    },
    onSuccess: (data) => {
      setFullBidTaskId(data.task_id)
      toast.success('已提交整篇生成', '生成完成后可直接下载 .docx')
    },
    onError: (err: any) => toast.error('整篇生成失败', extractErrMsg(err)),
  })

  const fullBidStatus = useQuery({
    queryKey: ['docgen-task', fullBidTaskId],
    queryFn: async () => (await docgenApi.getTaskStatus(fullBidTaskId!)).data,
    enabled: !!fullBidTaskId,
    refetchInterval: (q) => {
      const s = q.state.data?.status
      return s === 'done' || s === 'failed' ? false : 4000
    },
  })

  // ----- 草稿输入处理 -----
  const updateDraft = (kind: MaterialKind, idx: number, patch: Partial<DraftMaterial>) => {
    setDrafts(prev => {
      const arr = [...(prev[kind] || [])]
      arr[idx] = { ...arr[idx], ...patch }
      return { ...prev, [kind]: arr }
    })
  }
  const addDraft = (kind: MaterialKind) => {
    setDrafts(prev => ({ ...prev, [kind]: [...(prev[kind] || []), { kind, text: '', fileName: null }] }))
  }
  const removeDraft = (kind: MaterialKind, idx: number) => {
    setDrafts(prev => {
      const arr = [...(prev[kind] || [])]
      arr.splice(idx, 1)
      return { ...prev, [kind]: arr }
    })
  }

  const handleFile = async (kind: MaterialKind, idx: number, file: File) => {
    // Mark as loading; the MaterialCard below shows a spinner next to
    // the file label so the user knows extraction is in progress.
    updateDraft(kind, idx, { fileName: file.name, text: '' })
    try {
      const text = await extractFileText(file)
      if (!text.trim()) {
        throw new Error('文件解析后内容为空')
      }
      updateDraft(kind, idx, { text, fileName: file.name })
    } catch (err: any) {
      // Roll back the filename so the user sees the parse failed.
      updateDraft(kind, idx, { fileName: null, text: '' })
      toast.error('文件解析失败', err?.message || String(err))
    }
  }

  // 把 markdown 表格等结构化内容粘进来时，提示用户文本超过 N 字
  const draftCharCount = (kind: MaterialKind) =>
    (drafts[kind] || []).reduce((sum, d) => sum + d.text.length, 0)

  return (
    <div className="flex-1 overflow-y-auto scrollbar-thin bg-ink-50 dark:bg-ink-900">
      <BidStepper current={step} />
      <div className="max-w-5xl mx-auto px-6 py-8">
        {step === 0 && (
          <Step1Upload
            drafts={drafts}
            summary={summary}
            materials={materials}
            updateDraft={updateDraft}
            addDraft={addDraft}
            removeDraft={removeDraft}
            handleFile={handleFile}
            draftCharCount={draftCharCount}
            onUpload={kind => uploadMutation.mutate(kind)}
            uploadPending={uploadMutation.isPending}
            onParse={() => parseMutation.mutate()}
            parsePending={parseMutation.isPending}
            allRequiredPresent={allRequiredPresent}
            requiredPresent={requiredPresent}
            onDelete={id => deleteMutation.mutate(id)}
            deleting={deleteMutation.isPending}
          />
        )}

        {step === 1 && (
          <Step2Review
            editedByKind={editedByKind}
            setEditedByKind={setEditedByKind}
            materials={materials}
            onBack={() => setStep(0)}
            onSave={() => saveMutation.mutate()}
            saving={saveMutation.isPending}
            onProceed={() => proceedMutation.mutate()}
            proceeding={proceedMutation.isPending}
            onReparse={() => parseMutation.mutate()}
            reparsing={parseMutation.isPending}
            onFullBid={() => fullBidMutation.mutate()}
            fullBidPending={fullBidMutation.isPending}
            fullBidTask={fullBidStatus.data ?? null}
          />
        )}
      </div>
    </div>
  )
}

// ============================================================================
// 步骤1 — 多类别材料上传
// ============================================================================

interface Step1Props {
  drafts: Record<MaterialKind, DraftMaterial[]>
  summary: MaterialSummary
  materials: BidMaterial[]
  updateDraft: (kind: MaterialKind, idx: number, patch: Partial<DraftMaterial>) => void
  addDraft: (kind: MaterialKind) => void
  removeDraft: (kind: MaterialKind, idx: number) => void
  handleFile: (kind: MaterialKind, idx: number, file: File) => void
  draftCharCount: (kind: MaterialKind) => number
  onUpload: (kind: MaterialKind) => void
  uploadPending: boolean
  onParse: () => void
  parsePending: boolean
  allRequiredPresent: boolean
  requiredPresent: (kind: MaterialKind) => boolean
  onDelete: (id: string) => void
  deleting: boolean
}

function Step1Upload({
  drafts, summary, materials, updateDraft, addDraft, removeDraft, handleFile,
  draftCharCount, onUpload, uploadPending, onParse, parsePending,
  allRequiredPresent, requiredPresent, onDelete, deleting,
}: Step1Props) {
  const totalSaved = summary.total
  const totalDrafts = KIND_CATALOG.reduce((acc, k) => acc + (drafts[k.kind]?.filter(d => d.text.trim()).length ?? 0), 0)
  const totalChars = KIND_CATALOG.reduce((acc, k) => acc + draftCharCount(k.kind), 0) +
    Object.values(summary.by_kind).reduce((acc, item) => acc + (item?.total_chars ?? 0), 0)

  return (
    <section className="space-y-5 animate-fade-in">
      <div className="flex items-end justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold text-ink-900 dark:text-white">步骤 1 · 上传标书材料</h1>
          <p className="text-sm text-ink-500 dark:text-ink-400 mt-1">
            按类别上传编制前期所需的 5 类原始材料。AI 将按类别分别抽取结构化字段，作为后续标书章节的事实依据。
          </p>
        </div>
        <div className="hidden md:flex items-center gap-2 text-[11px] text-ink-500 dark:text-ink-400 shrink-0">
          <span className="px-2 py-1 rounded-md bg-white dark:bg-ink-800 border border-ink-200 dark:border-ink-700 tabular-nums">
            {totalSaved} 条已保存
          </span>
          {totalDrafts > 0 && (
            <span className="px-2 py-1 rounded-md bg-amber-50 dark:bg-amber-900/30 text-amber-700 dark:text-amber-300 border border-amber-200 dark:border-amber-700 tabular-nums">
              {totalDrafts} 条待保存
            </span>
          )}
          <span className="px-2 py-1 rounded-md bg-white dark:bg-ink-800 border border-ink-200 dark:border-ink-700 tabular-nums">
            共 {Math.round(totalChars / 1000)}k 字
          </span>
        </div>
      </div>

      {/* 必填提示 */}
      <div className="flex items-start gap-2 p-3 rounded-lg bg-brand-50/50 dark:bg-brand-900/20 border border-brand-200/60 dark:border-brand-800/60">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" className="text-brand-600 dark:text-brand-400 mt-0.5 shrink-0">
          <circle cx="12" cy="12" r="10" />
          <line x1="12" y1="16" x2="12" y2="12" />
          <line x1="12" y1="8" x2="12.01" y2="8" />
        </svg>
        <div className="text-xs text-ink-600 dark:text-ink-400 leading-relaxed">
          <strong className="text-ink-900 dark:text-white">招标文件 (tender) 必填</strong>，其它 4 类可选；点击
          <kbd className="mx-1 px-1.5 py-0.5 rounded border border-ink-300 dark:border-ink-700 bg-white dark:bg-ink-800 text-[10px]">添加</kbd>
          可对同一类别追加多轮上传（如答疑、补充协议）。所有材料 <strong className="text-ink-900 dark:text-white">"开始解析"</strong> 后会按类别分别送入 LLM 抽取结构化字段。
        </div>
      </div>

      {/* 5 类材料卡片 */}
      <div className="grid grid-cols-1 gap-4">
        {KIND_CATALOG.map(cat => (
          <MaterialCard
            key={cat.kind}
            cat={cat}
            savedItems={materials.filter(m => m.kind === cat.kind)}
            drafts={drafts[cat.kind] || []}
            updateDraft={(idx, patch) => updateDraft(cat.kind, idx, patch)}
            addDraft={() => addDraft(cat.kind)}
            removeDraft={idx => removeDraft(cat.kind, idx)}
            handleFile={(idx, file) => handleFile(cat.kind, idx, file)}
            onSave={() => onUpload(cat.kind)}
            saving={uploadPending}
            onDelete={onDelete}
            deleting={deleting}
            isRequiredPresent={requiredPresent(cat.kind)}
          />
        ))}
      </div>

      <div className="flex items-center justify-between pt-2 border-t border-ink-100 dark:border-ink-700 sticky bottom-0 bg-ink-50/80 dark:bg-ink-900/80 backdrop-blur -mx-6 px-6 py-3">
        <div className="text-xs text-ink-500 dark:text-ink-400">
          {allRequiredPresent ? (
            <span className="inline-flex items-center gap-1 text-emerald-600 dark:text-emerald-400">
              <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round">
                <polyline points="20 6 9 17 4 12" />
              </svg>
              必填材料已就绪
            </span>
          ) : (
            <span className="inline-flex items-center gap-1 text-amber-600 dark:text-amber-400">
              <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round">
                <circle cx="12" cy="12" r="10" />
                <line x1="12" y1="8" x2="12" y2="12" />
                <line x1="12" y1="16" x2="12.01" y2="16" />
              </svg>
              请至少上传一条招标文件
            </span>
          )}
        </div>
        <Button
          variant="primary"
          loading={parsePending}
          disabled={!allRequiredPresent}
          onClick={onParse}
          leftIcon={
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round">
              <path d="M12 2L2 7l10 5 10-5-10-5z" />
              <polyline points="2 17 12 22 22 17" />
              <polyline points="2 12 12 17 22 12" />
            </svg>
          }
        >
          开始解析
        </Button>
      </div>
    </section>
  )
}

// 单个材料类别卡片
interface MaterialCardProps {
  cat: typeof KIND_CATALOG[number]
  savedItems: BidMaterial[]
  drafts: DraftMaterial[]
  updateDraft: (idx: number, patch: Partial<DraftMaterial>) => void
  addDraft: () => void
  removeDraft: (idx: number) => void
  handleFile: (idx: number, file: File) => void
  onSave: () => void
  saving: boolean
  onDelete: (id: string) => void
  deleting: boolean
  isRequiredPresent: boolean
}

function MaterialCard({
  cat, savedItems, drafts, updateDraft, addDraft, removeDraft, handleFile,
  onSave, saving, onDelete, deleting, isRequiredPresent,
}: MaterialCardProps) {
  const hasDrafts = drafts.some(d => d.text.trim().length > 0)
  const fileRef = useRef<HTMLInputElement | null>(null)
  const totalChars = useMemo(
    () => drafts.reduce((acc, d) => acc + d.text.length, 0),
    [drafts],
  )

  return (
    <div className={`rounded-xl border ${cat.accent} overflow-hidden`}>
      <div className="px-4 py-3 flex items-center gap-3">
        <span className="text-2xl">{cat.emoji}</span>
        <div className="flex-1 min-w-0">
          <div className="flex items-center gap-2">
            <h3 className="font-semibold text-ink-900 dark:text-white text-sm">
              {cat.label}
            </h3>
            {cat.required ? (
              <span className="px-1.5 py-0.5 text-[10px] font-semibold rounded bg-red-100 text-red-700 dark:bg-red-900/40 dark:text-red-300">
                必填
              </span>
            ) : (
              <span className="px-1.5 py-0.5 text-[10px] rounded bg-ink-100 text-ink-500 dark:bg-ink-700 dark:text-ink-400">
                选填
              </span>
            )}
            {savedItems.length > 0 && (
              <span className="px-1.5 py-0.5 text-[10px] rounded-full bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-300 tabular-nums">
                已保存 {savedItems.length} 条
              </span>
            )}
            {isRequiredPresent && !cat.required && (
              <span className="px-1.5 py-0.5 text-[10px] rounded-full bg-brand-100 text-brand-700 dark:bg-brand-900/40 dark:text-brand-300">
                已就绪
              </span>
            )}
          </div>
          <p className="text-[11px] text-ink-500 dark:text-ink-400 mt-0.5">{cat.hint}</p>
        </div>
        <button
          type="button"
          onClick={addDraft}
          className="shrink-0 inline-flex items-center gap-1 px-2 py-1 text-xs text-brand-700 dark:text-brand-300 hover:bg-brand-100 dark:hover:bg-brand-900/40 rounded-md transition-colors"
        >
          <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round">
            <line x1="12" y1="5" x2="12" y2="19" />
            <line x1="5" y1="12" x2="19" y2="12" />
          </svg>
          添加
        </button>
      </div>

      {/* 已保存材料列表 */}
      {savedItems.length > 0 && (
        <ul className="px-4 pb-2 space-y-1">
          {savedItems.map(m => (
            <li key={m.id} className="flex items-center gap-2 text-xs text-ink-600 dark:text-ink-300 px-2 py-1.5 rounded-md bg-white/60 dark:bg-ink-900/40 border border-ink-200/50 dark:border-ink-700/50">
              <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" className="text-emerald-500 shrink-0">
                <polyline points="20 6 9 17 4 12" />
              </svg>
              <span className="truncate flex-1">
                {m.file_name || (m.source_type === 'text' ? '粘贴文本' : '材料')} · {Math.round((m.content_text?.length ?? 0) / 100) / 10}k 字
              </span>
              <span className="text-[10px] text-ink-400 dark:text-ink-500 tabular-nums shrink-0">
                {m.status === 'parsed' ? '已解析' : '已上传'}
              </span>
              <button
                type="button"
                onClick={() => onDelete(m.id)}
                disabled={deleting}
                className="text-ink-400 hover:text-red-500 disabled:opacity-50 transition-colors"
                title="删除"
              >
                <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                  <polyline points="3 6 5 6 21 6" />
                  <path d="M19 6l-2 14a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2L5 6" />
                </svg>
              </button>
            </li>
          ))}
        </ul>
      )}

      {/* 草稿输入区 */}
      {drafts.length > 0 && (
        <div className="px-4 pb-4 space-y-3">
          {drafts.map((d, idx) => (
            <div key={idx} className="rounded-lg bg-white dark:bg-ink-900 border border-ink-200 dark:border-ink-700 p-3 space-y-2">
              <div className="flex items-center justify-between">
                <span className="text-[11px] text-ink-500 dark:text-ink-400 font-medium">
                  第 {savedItems.length + idx + 1} 条{d.fileName ? ` · ${d.fileName}` : ''}
                </span>
                <button
                  type="button"
                  onClick={() => removeDraft(idx)}
                  className="text-[11px] text-ink-400 hover:text-red-500 transition-colors"
                >
                  移除
                </button>
              </div>
              <TextArea
                value={d.text}
                onChange={(e) => updateDraft(idx, { text: e.target.value })}
                rows={4}
                placeholder={cat.placeholder}
                className="text-xs"
              />
              <div className="flex items-center gap-2">
                <label className="flex-1 cursor-pointer">
                  <input
                    ref={fileRef}
                    type="file"
                    accept={cat.accept}
                    className="hidden"
                    onChange={(e) => {
                      const f = e.target.files?.[0]
                      if (f) handleFile(idx, f)
                    }}
                  />
                  <span className="flex items-center justify-center gap-1.5 px-2 py-1.5 text-xs bg-white dark:bg-ink-800 border border-ink-200 dark:border-ink-700 rounded-lg hover:bg-ink-50 dark:hover:bg-ink-700 transition-colors truncate text-ink-600 dark:text-ink-300">
                    <svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                      <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" />
                      <polyline points="17 8 12 3 7 8" />
                      <line x1="12" y1="3" x2="12" y2="15" />
                    </svg>
                    <span className="truncate">{d.fileName ?? '上传文件'}</span>
                  </span>
                </label>
                <span className="text-[10px] text-ink-400 dark:text-ink-500 tabular-nums shrink-0">
                  {d.text.length} 字
                </span>
              </div>
            </div>
          ))}
          {hasDrafts && (
            <Button
              size="sm"
              variant="secondary"
              loading={saving}
              onClick={onSave}
              className="ml-auto block"
            >
              保存本类材料
            </Button>
          )}
          {totalChars > 0 && (
            <div className="text-[10px] text-ink-400 dark:text-ink-500 text-right">
              本类草稿合计 {totalChars} 字
            </div>
          )}
        </div>
      )}
    </div>
  )
}

// ============================================================================
// 步骤2 — 按类别审核编辑
// ============================================================================

interface Step2Props {
  editedByKind: Record<MaterialKind, any>
  setEditedByKind: React.Dispatch<React.SetStateAction<Record<MaterialKind, any>>>
  materials: BidMaterial[]
  onBack: () => void
  onSave: () => void
  saving: boolean
  onProceed: () => void
  proceeding: boolean
  onReparse: () => void
  reparsing: boolean
  onFullBid: () => void
  fullBidPending: boolean
  fullBidTask: DocgenTaskStatus | null
}

function Step2Review({
  editedByKind, setEditedByKind, materials,
  onBack, onSave, saving, onProceed, proceeding,
  onReparse, reparsing,
  onFullBid, fullBidPending, fullBidTask,
}: Step2Props) {
  const setField = (kind: MaterialKind, key: string, val: any) => {
    setEditedByKind(prev => ({ ...prev, [kind]: { ...prev[kind], [key]: val } }))
  }
  const getField = (kind: MaterialKind, key: string): any => editedByKind[kind]?.[key]

  // 决定步骤 2 展示哪些类别：
  //   - 优先：AI 解析返回了非空字段的类别
  //   - 兜底：用户已上传该类别材料（即使 LLM 没抽出字段，也展示空表单让他手填）
  // 这样无论 dev 模式（LLM mock 永远返回 {}）还是线上 LLM 抽不到字段，
  // 用户都能看到对应卡片而不是"暂无解析结果"。
  const kindsToShow = KIND_CATALOG.filter(k => {
    const data = editedByKind[k.kind] || {}
    const hasParsed = Object.values(data).some(
      v => v !== '' && !(Array.isArray(v) && v.length === 0),
    )
    if (hasParsed) return true
    return materials.some(m => m.kind === k.kind)
  })

  // 整体解析是否完全为空（用于顶部提示条）
  const allParsedEmpty = kindsToShow.every(k => {
    const data = editedByKind[k.kind] || {}
    return !Object.values(data).some(
      v => v !== '' && !(Array.isArray(v) && v.length === 0),
    )
  })

  // 预计算每个类别卡片的"材料上传提示"信息，避免在 JSX 里写 IIFE。
  // 结构：{ kind: { count, preview } }，仅在「该类别有材料但无解析字段」时填充。
  const cardHints: Partial<Record<MaterialKind, { count: number; preview: string }>> = {}
  for (const cat of kindsToShow) {
    const data = editedByKind[cat.kind] || {}
    const hasParsed = Object.values(data).some(
      v => v !== '' && !(Array.isArray(v) && v.length === 0),
    )
    if (hasParsed) continue
    const catMats = materials.filter(m => m.kind === cat.kind)
    if (catMats.length === 0) continue
    const preview = (catMats[0]?.content_text || '')
      .slice(0, 120)
      .replace(/\s+/g, ' ')
      .trim()
    cardHints[cat.kind] = { count: catMats.length, preview }
  }

  return (
    <section className="space-y-5 animate-fade-in">
      <div className="flex items-end justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold text-ink-900 dark:text-white">步骤 2 · 审核解析结果</h1>
          <p className="text-sm text-ink-500 dark:text-ink-400 mt-1">
            按类别核对 AI 抽取的信息，可直接编辑字段。确认无误后生成标书大纲。
          </p>
        </div>
        <Button variant="ghost" size="sm" onClick={onBack}>返回补充材料</Button>
      </div>

      <div className="space-y-4">
        {kindsToShow.length === 0 && (
          <div className="p-6 text-center text-sm text-ink-500 dark:text-ink-400 rounded-lg border border-dashed border-ink-200 dark:border-ink-700">
            暂无材料，请返回步骤 1 上传材料并点击"开始解析"
          </div>
        )}

        {allParsedEmpty && kindsToShow.length > 0 && (
          <div className="flex items-start gap-2 p-3 rounded-lg bg-amber-50/60 dark:bg-amber-900/20 border border-amber-200/70 dark:border-amber-800/50">
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" className="text-amber-600 dark:text-amber-400 mt-0.5 shrink-0">
              <path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z" />
              <line x1="12" y1="9" x2="12" y2="13" />
              <line x1="12" y1="17" x2="12.01" y2="17" />
            </svg>
            <div className="flex-1 text-xs text-ink-600 dark:text-ink-300 leading-relaxed">
              <strong className="text-ink-900 dark:text-white">AI 未抽取到结构化字段</strong>
              （dev 模式或 LLM 调用失败）。下方字段为空，可直接手填，或
              <button
                type="button"
                onClick={onReparse}
                disabled={reparsing}
                className="mx-1 underline text-brand-600 dark:text-brand-400 hover:text-brand-700 disabled:opacity-50"
              >
                {reparsing ? '重新解析中…' : '重新解析一次'}
              </button>
              触发 LLM 重抽。
            </div>
          </div>
        )}

        {kindsToShow.map(cat => (
          <div key={cat.kind} className={`rounded-xl border ${cat.accent} p-4 space-y-3`}>
            <div className="flex items-center gap-2 pb-2 border-b border-ink-100/50 dark:border-ink-700/50">
              <span className="text-xl">{cat.emoji}</span>
              <h3 className="font-semibold text-ink-900 dark:text-white text-sm">{cat.label}</h3>
              <span className="text-[11px] text-ink-500 dark:text-ink-400">解析字段</span>
            </div>
            {cardHints[cat.kind] && (
              <div className="rounded-md bg-white/60 dark:bg-ink-900/40 border border-ink-200/50 dark:border-ink-700/50 px-3 py-2 text-[11px] text-ink-500 dark:text-ink-400">
                <div className="font-medium text-ink-700 dark:text-ink-300 mb-0.5">
                  已上传 {cardHints[cat.kind]!.count} 份材料，未抽取到结构化字段
                </div>
                {cardHints[cat.kind]!.preview && (
                  <div className="text-ink-400 dark:text-ink-500 truncate">
                    原文预览：{cardHints[cat.kind]!.preview}…
                  </div>
                )}
              </div>
            )}
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              {KIND_FIELDS[cat.kind].map(f => {
                if (f.type === 'list') {
                  return (
                    <label key={f.key} className="block md:col-span-2">
                      <span className="block text-xs text-ink-500 dark:text-ink-400 mb-1">{f.label}</span>
                      <TextArea
                        value={arrayToText(getField(cat.kind, f.key))}
                        onChange={(e) => setField(cat.kind, f.key, textToArray(e.target.value))}
                        rows={Math.max(3, Math.min(8, textToArray(String(getField(cat.kind, f.key) || '')).length))}
                        placeholder="每行一条…"
                        className="text-xs"
                      />
                    </label>
                  )
                }
                return (
                  <label key={f.key} className="block">
                    <span className="block text-xs text-ink-500 dark:text-ink-400 mb-1">{f.label}</span>
                    <TextInput
                      value={String(getField(cat.kind, f.key) || '')}
                      onChange={(e) => setField(cat.kind, f.key, e.target.value)}
                      className="text-xs"
                    />
                  </label>
                )
              })}
            </div>
          </div>
        ))}
      </div>

      <div className="flex items-center justify-between pt-2 border-t border-ink-100 dark:border-ink-700">
        <Button variant="ghost" onClick={onSave} loading={saving}>
          保存草稿
        </Button>
        <Button variant="primary" loading={proceeding} onClick={onProceed}>
          确认并生成大纲 →
        </Button>
      </div>

      {/* 备选路径：跳过"大纲 → 逐章"，直接由 docgen-svc 端到端出整篇 .docx */}
      <div className="rounded-xl border border-dashed border-ink-200 dark:border-ink-700 p-4 space-y-3">
        <div className="flex items-start justify-between gap-4">
          <div>
            <h3 className="text-sm font-semibold text-ink-900 dark:text-white">
              ⚡ 备选：一键生成完整标书
            </h3>
            <p className="text-xs text-ink-500 dark:text-ink-400 mt-1 leading-relaxed">
              跳过逐章编辑，把全部材料交给 AI 跑完整流程（解析 → 大纲 → 撰写 →
              配图 → 合规审查 → 排版），直接产出 .docx。耗时较长，适合先要一版初稿的场景。
            </p>
          </div>
          <Button
            variant="ghost"
            size="sm"
            loading={fullBidPending}
            disabled={fullBidTask?.status === 'pending' || fullBidTask?.status === 'running'}
            onClick={onFullBid}
          >
            开始整篇生成
          </Button>
        </div>

        {fullBidTask && (
          <div className="rounded-lg bg-ink-50 dark:bg-ink-800/50 px-3 py-2 text-xs text-ink-600 dark:text-ink-300 flex items-center justify-between gap-3">
            <span>
              {fullBidTask.status === 'pending' && '排队中…'}
              {fullBidTask.status === 'running' && '生成中，可离开页面稍后回来查看…'}
              {fullBidTask.status === 'done' &&
                `生成完成${fullBidTask.issues ? `（合规提示 ${fullBidTask.issues} 条）` : ''}`}
              {fullBidTask.status === 'failed' && `生成失败：${fullBidTask.error || '未知错误'}`}
            </span>
            {fullBidTask.status === 'done' && (
              <Button
                variant="primary"
                size="sm"
                onClick={async () => {
                  try {
                    const { blob, filename } = await docgenApi.download(fullBidTask.id)
                    triggerDownload(blob, filename)
                  } catch (err: any) {
                    toast.error('下载失败', extractErrMsg(err))
                  }
                }}
              >
                下载 .docx
              </Button>
            )}
          </div>
        )}
      </div>
    </section>
  )
}

/** 把 Blob 存盘：临时 <a download> 点一下就走。 */
function triggerDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  document.body.removeChild(a)
  setTimeout(() => URL.revokeObjectURL(url), 0)
}
