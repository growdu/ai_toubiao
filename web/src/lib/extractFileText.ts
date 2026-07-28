// Browser-side text extractor for the 5 material file types.
//
// We do extraction on the client (instead of sending the binary to
// the backend) for three reasons:
//   1. Avoids the api-gateway's 1 MB body limit on POST /materials
//      (a typical .docx/.pdf is 1-5 MB).
//   2. Lets the user see the extracted text immediately and edit it
//      before saving — better UX than "uploading, then parsing on
//      the server, then re-displaying".
//   3. No need to wire a separate binary-upload endpoint just for
//      the wizard.
//
// Each extractor has a fast path on extension AND a fallback on
// MIME type, so a `Content-Type` of `application/octet-stream` from
// a drag-and-drop still routes correctly.
//
// Errors are returned as plain Error with a human-readable message;
// the UI surfaces them via toast and falls back to "paste text".

// Use the browser entry explicitly. mammoth's package.json has a
// "browser" field that swaps unzip.js for an arrayBuffer-friendly
// version, but vitest's resolver occasionally ignores the field —
// so we import the browser entry directly to stay portable.
import mammoth from 'mammoth/mammoth.browser.js'
import * as XLSX from 'xlsx'

// pdfjs-dist v4 is ESM-only; we import the legacy build for webpack-
// free Vite compatibility. The legacy build inlines a worker and
// doesn't require a separate worker URL.
import * as pdfjsLib from 'pdfjs-dist/legacy/build/pdf.mjs'

// pdf.js needs a worker; we point it at the bundled legacy worker.
// Using the `?url` suffix tells Vite to emit a copy at build time.
import pdfWorkerUrl from 'pdfjs-dist/legacy/build/pdf.worker.mjs?url'
pdfjsLib.GlobalWorkerOptions.workerSrc = pdfWorkerUrl

const MAX_FILE_BYTES = 50 * 1024 * 1024 // 50 MB hard cap

export interface ExtractProgress {
  /** stage label for the UI */
  stage: string
  /** 0..1, undefined if not measurable */
  ratio?: number
}

export async function extractFileText(
  file: File,
  onProgress?: (p: ExtractProgress) => void,
): Promise<string> {
  if (file.size > MAX_FILE_BYTES) {
    throw new Error(
      `文件过大 (${(file.size / 1024 / 1024).toFixed(1)} MB > 50 MB)，请压缩或拆分后重试`,
    )
  }

  const ext = (file.name.split('.').pop() || '').toLowerCase()
  const mime = (file.type || '').toLowerCase()

  const kind = detectKind(ext, mime)
  switch (kind) {
    case 'txt':
    case 'md':
      onProgress?.({ stage: '读取文本', ratio: 0.5 })
      const txt = await readAsText(file, kind === 'md' ? 'utf-8' : 'utf-8')
      onProgress?.({ stage: '完成', ratio: 1 })
      return txt
    case 'docx':
      onProgress?.({ stage: '解析 .docx', ratio: 0.1 })
      return await extractDocx(file, onProgress)
    case 'doc':
      // .doc (legacy binary Word format) — mammoth can't handle it.
      throw new Error(
        '暂不支持 .doc 格式（旧版 Word 二进制）。请在 Word 中「另存为 .docx」后重新上传。',
      )
    case 'pdf':
      onProgress?.({ stage: '解析 .pdf', ratio: 0.1 })
      return await extractPdf(file, onProgress)
    case 'xlsx':
    case 'xls':
      onProgress?.({ stage: '解析电子表格', ratio: 0.1 })
      return await extractXlsx(file, onProgress)
    case 'csv':
      onProgress?.({ stage: '读取 CSV', ratio: 0.5 })
      return await readAsText(file, 'utf-8')
    default:
      throw new Error(
        `不支持的文件格式：.${ext || '?'}（仅支持 .txt / .md / .docx / .pdf / .xlsx / .xls / .csv）`,
      )
  }
}

type Kind = 'txt' | 'md' | 'docx' | 'doc' | 'pdf' | 'xlsx' | 'xls' | 'csv'

function detectKind(ext: string, mime: string): Kind {
  // Extension wins, then MIME.
  if (ext === 'txt') return 'txt'
  if (ext === 'md' || ext === 'markdown') return 'md'
  if (ext === 'docx') return 'docx'
  if (ext === 'doc') return 'doc'
  if (ext === 'pdf') return 'pdf'
  if (ext === 'xlsx') return 'xlsx'
  if (ext === 'xls') return 'xls'
  if (ext === 'csv') return 'csv'
  if (mime === 'text/plain') return 'txt'
  if (mime === 'text/markdown') return 'md'
  if (mime.includes('wordprocessingml') || mime === 'application/vnd.openxmlformats-officedocument.wordprocessingml.document') return 'docx'
  if (mime === 'application/msword') return 'doc'
  if (mime === 'application/pdf') return 'pdf'
  if (mime.includes('spreadsheetml') || mime === 'application/vnd.ms-excel') return 'xlsx'
  if (mime === 'text/csv') return 'csv'
  return '' as unknown as Kind
}

function readAsText(file: File, encoding: string): Promise<string> {
  return new Promise((resolve, reject) => {
    const r = new FileReader()
    r.onload = () => resolve(String(r.result ?? ''))
    r.onerror = () => reject(new Error('文件读取失败'))
    r.readAsText(file, encoding)
  })
}

function readAsArrayBuffer(file: File): Promise<ArrayBuffer> {
  return new Promise((resolve, reject) => {
    const r = new FileReader()
    r.onload = () => resolve(r.result as ArrayBuffer)
    r.onerror = () => reject(new Error('文件读取失败'))
    r.readAsArrayBuffer(file)
  })
}

async function extractDocx(file: File, onProgress?: (p: ExtractProgress) => void): Promise<string> {
  const buf = await readAsArrayBuffer(file)
  onProgress?.({ stage: '解析 .docx', ratio: 0.5 })
  // mammoth accepts an options object with one of:
  //   - path:    filesystem path (Node only)
  //   - arrayBuffer:  ArrayBuffer or SharedArrayBuffer (browser-safe)
  //   - buffer:  Node Buffer (Node only)
  // We use arrayBuffer so the same code works in browser and in
  // vitest (happy-dom). Mammoth never copies the buffer, so this is
  // zero-cost.
  const result = await mammoth.extractRawText({ arrayBuffer: buf })
  if (result.messages.length > 0) {
    // Mammoth reports warnings (e.g. unsupported images) as messages;
    // we don't surface them individually unless extraction actually
    // produced no text at all.
    console.warn('[extractDocx] mammoth messages:', result.messages)
  }
  const text = (result.value || '').trim()
  if (!text) {
    throw new Error('.docx 文件解析后没有文本内容，可能全是图片或表格')
  }
  onProgress?.({ stage: '完成', ratio: 1 })
  return text
}

async function extractPdf(file: File, onProgress?: (p: ExtractProgress) => void): Promise<string> {
  const buf = await readAsArrayBuffer(file)
  // pdfjs wants the buffer, not a Uint8Array, but it copies internally.
  const loadingTask = pdfjsLib.getDocument({ data: buf })
  const pdf = await loadingTask.promise
  const total = pdf.numPages
  const parts: string[] = []
  for (let i = 1; i <= total; i++) {
    const page = await pdf.getPage(i)
    const content = await page.getTextContent()
    // Reconstruct text from text items. We join items with a space and
    // collapse double-newlines only between pages (preserves intra-
    // page paragraph breaks that the PDF author put in).
    const line = content.items
      .map((it: any) => ('str' in it ? it.str : ''))
      .join(' ')
      .replace(/[ \t]+/g, ' ')
      .trim()
    parts.push(line)
    onProgress?.({ stage: `解析 .pdf  第 ${i}/${total} 页`, ratio: i / total })
  }
  const text = parts.join('\n\n').trim()
  if (!text) {
    throw new Error('.pdf 文件解析后没有文本内容（可能是扫描件/纯图片）')
  }
  return text
}

async function extractXlsx(file: File, onProgress?: (p: ExtractProgress) => void): Promise<string> {
  const buf = await readAsArrayBuffer(file)
  onProgress?.({ stage: '读取 sheet', ratio: 0.3 })
  const wb = XLSX.read(buf, { type: 'array' })
  const out: string[] = []
  for (let s = 0; s < wb.SheetNames.length; s++) {
    const name = wb.SheetNames[s]
    onProgress?.({ stage: `sheet ${s + 1}/${wb.SheetNames.length}: ${name}`, ratio: 0.3 + 0.7 * (s / wb.SheetNames.length) })
    const sheet = wb.Sheets[name]
    if (!sheet) continue
    // defval: '' keeps empty cells as empty strings instead of being
    // skipped — important for 工程量清单 where the row layout itself
    // carries meaning.
    const rows = XLSX.utils.sheet_to_json<Record<string, unknown>>(sheet, {
      header: 1,
      defval: '',
      blankrows: false,
      raw: false, // formatted strings, not raw cell values
    })
    if (rows.length === 0) continue
    out.push(`# Sheet: ${name}`)
    for (const row of rows) {
      if (Array.isArray(row)) {
        out.push((row as unknown[]).map(c => String(c ?? '').trim()).filter(Boolean).join(' | '))
      }
    }
  }
  const text = out.join('\n').trim()
  if (!text) {
    throw new Error('电子表格为空')
  }
  onProgress?.({ stage: '完成', ratio: 1 })
  return text
}
