// Real-file test: parse the actual 产品需求书.docx that ships with the
// repo. Skipped if the file is absent (e.g. CI without test fixtures).
import { describe, it, expect } from 'vitest'
import { extractFileText } from './extractFileText'
import { existsSync, readFileSync } from 'node:fs'
import path from 'node:path'

// __dirname is web/src/lib; the file is at the repo root.
const FILE = path.resolve(__dirname, '../../../产品需求书-投标文件编制AI工具.docx')

describe.skipIf(!existsSync(FILE))('extractFileText: real .docx', () => {
  it('extracts readable Chinese text from the product spec docx', async () => {
    const buf = readFileSync(FILE)
    const file = new File([buf], 'spec.docx', {
      type: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
    })
    const text = await extractFileText(file)
    expect(text.length).toBeGreaterThan(100)
    expect(text).toMatch(/[\u4e00-\u9fa5]/)
    expect(text).toContain('投标')
  })
})
