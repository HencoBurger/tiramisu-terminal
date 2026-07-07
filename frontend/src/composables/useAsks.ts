import { reactive } from 'vue'

export interface AskQuestion {
  question: string
  options?: string[]
}

export interface AskRequest {
  reqId: string
  questions: AskQuestion[]
}

// Per-tab pending ask_user request. The Go agent loop blocks on one at a time
// per tab, so a single request per tab is sufficient (mirrors usePermissions).
const pending = reactive<Record<string, AskRequest>>({})

export function useAsks() {
  function set(tabId: string, req: AskRequest) {
    pending[tabId] = req
  }
  function clear(tabId: string) {
    delete pending[tabId]
  }
  return { pending, set, clear }
}
