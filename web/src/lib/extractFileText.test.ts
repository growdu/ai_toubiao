// Smoke test for the file text extractor. We don't need real
// .docx/.pdf for these — File from a string exercises the txt/md
// paths and the error paths. Binary-format tests (docx, xlsx, pdf)
// are integration-tested via the upload UI in the dev environment.
import { describe, it, expect } from 'vitest'
import { extractFileText } from './extractFileText'

function makeFile(name: string, content: string, mime = ''): File {
  return new File([content], name, { type: mime })
}

describe('extractFileText', () => {
  it('reads plain .txt as UTF-8', async () => {
    const text = await extractFileText(makeFile('a.txt', 'hello world\n你好'))
    expect(text).toBe('hello world\n你好')
  })

  it('reads .md as text', async () => {
    const md = '# 标题\n\n- 列表项 1\n- 列表项 2'
    const text = await extractFileText(makeFile('a.md', md, 'text/markdown'))
    expect(text).toBe(md)
  })

  it('rejects .doc (legacy binary) with a helpful message', async () => {
    await expect(
      extractFileText(makeFile('old.doc', 'fake', 'application/msword'))
    ).rejects.toThrow(/不支持.*\.doc.*另存为.*\.docx/)
  })

  it('rejects unknown extensions with a clear message', async () => {
    await expect(
      extractFileText(makeFile('a.zip', 'fake', 'application/zip'))
    ).rejects.toThrow(/不支持的文件格式/)
  })

  it('rejects files larger than 50 MB', async () => {
    const big = 'x'.repeat(51 * 1024 * 1024)
    await expect(extractFileText(makeFile('big.txt', big))).rejects.toThrow(/文件过大/)
  })

  it('emits progress stages in order', async () => {
    const seen: string[] = []
    const text = await extractFileText(makeFile('a.txt', 'hi'), p => seen.push(p.stage))
    expect(text).toBe('hi')
    expect(seen).toEqual(['读取文本', '完成'])
  })
})
