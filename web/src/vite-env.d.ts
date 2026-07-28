/// <reference types="vite/client" />

declare module '*?url' {
  const src: string
  export default src
}

declare module 'pdfjs-dist/legacy/build/pdf.worker.mjs?url' {
  const src: string
  export default src
}

declare module 'mammoth/mammoth.browser.js' {
  export interface MammothMessage { type: string; message: string; }
  export interface MammothResult { value: string; messages: MammothMessage[]; }
  export function extractRawText(input: { arrayBuffer: ArrayBuffer | SharedArrayBuffer }): Promise<MammothResult>
  const _default: { extractRawText: typeof extractRawText }
  export default _default
}
