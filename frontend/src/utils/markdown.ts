export interface MarkdownRenderer {
  render: (source: string) => string
}

let markdownRendererPromise: Promise<MarkdownRenderer> | null = null
let externalLinkHookInstalled = false

const installExternalLinkHook = (DOMPurify: {
  addHook?: (entryPoint: 'afterSanitizeAttributes', hookFunction: (node: Element) => void) => void
}) => {
  if (externalLinkHookInstalled || typeof DOMPurify.addHook !== 'function') {
    return
  }
  externalLinkHookInstalled = true
  DOMPurify.addHook('afterSanitizeAttributes', (node: Element) => {
    if (node.tagName !== 'A') return
    const href = node.getAttribute('href')?.trim() || ''
    if (/^(?:https?:)?\/\//i.test(href)) {
      node.setAttribute('target', '_blank')
      node.setAttribute('rel', 'noopener noreferrer')
    }
  })
}

// 懒加载 markdown-it 与 DOMPurify，避免将 Markdown 解析与清洗依赖打入首屏主包。
export const loadMarkdownRenderer = (): Promise<MarkdownRenderer> => {
  if (!markdownRendererPromise) {
    markdownRendererPromise = Promise.all([import('markdown-it'), import('dompurify')])
      .then(([{ default: MarkdownIt }, { default: DOMPurify }]) => {
        installExternalLinkHook(DOMPurify)
        const md = new MarkdownIt({
          html: true,
          breaks: true,
          linkify: true,
        })
        return {
          render: (source: string) => DOMPurify.sanitize(md.render(source)),
        }
      })
      .catch((error) => {
        markdownRendererPromise = null
        throw error
      })
  }
  return markdownRendererPromise
}
