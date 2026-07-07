import { useTabs } from '../composables/useTabs'
import { usePermissions } from '../composables/usePermissions'
import { useAsks } from '../composables/useAsks'

// Normalized streaming event from the native chat runtime (Go AgentEvent).
export interface AgentEvent {
  type: string
  text?: string
  error?: string
  toolId?: string
  toolName?: string
  toolInputDelta?: string
  toolOutput?: string
  toolInput?: string
  reqId?: string
  usedTokens?: number
  budgetTokens?: number
  sentTokens?: number
  recvTokens?: number
  estimated?: boolean
}

// Applies an agent:event to the shared tab store — the same mutations parseSessionEvent
// uses, so the existing ChatPanel/MessageBubble/ToolUseBlock renderer is reused.
export function parseAgentEvent(tabId: string, ev: AgentEvent) {
  const { getTab, setTabStatus, addMessage, updateLastAssistantMessage } = useTabs()
  const tab = getTab(tabId)
  if (!tab) return

  switch (ev.type) {
    case 'message_start':
      addMessage(tabId, {
        role: 'assistant',
        content: '',
        toolUse: [],
        timestamp: Date.now(),
        isStreaming: true,
        reasoning: '',
      })
      setTabStatus(tabId, 'thinking')
      tab.workerActivity = ''
      useAsks().clear(tabId)
      break

    case 'text_delta': {
      const text = ev.text
      if (text) {
        updateLastAssistantMessage(tabId, (msg) => {
          msg.content += text
        })
        tab.statsRecvChars = (tab.statsRecvChars || 0) + text.length
      }
      break
    }

    case 'reasoning_delta': {
      const text = ev.text
      if (text) {
        updateLastAssistantMessage(tabId, (msg) => {
          msg.reasoning = (msg.reasoning || '') + text
        })
        tab.statsRecvChars = (tab.statsRecvChars || 0) + text.length
        setTabStatus(tabId, 'thinking')
      }
      break
    }

    case 'tool_use_start':
      setTabStatus(tabId, 'tool_use')
      updateLastAssistantMessage(tabId, (msg) => {
        msg.toolUse.push({ id: ev.toolId || '', name: ev.toolName || '', input: '', output: undefined })
      })
      break

    case 'tool_input_delta': {
      const delta = ev.toolInputDelta
      if (delta) {
        updateLastAssistantMessage(tabId, (msg) => {
          const t = msg.toolUse.find((x) => x.id === ev.toolId)
          if (t) t.input += delta
        })
        tab.statsRecvChars = (tab.statsRecvChars || 0) + delta.length
      }
      break
    }

    case 'tool_result':
      // The tool may belong to an earlier assistant message — search backward by id.
      for (let i = tab.messages.length - 1; i >= 0; i--) {
        const t = tab.messages[i].toolUse.find((x) => x.id === ev.toolId)
        if (t) {
          t.output = ev.toolOutput || '(no output)'
          break
        }
      }
      tab.workerActivity = ''
      break

    case 'usage':
      // Context meter: tokens used vs. the budget at which history gets compacted.
      tab.contextUsed = ev.usedTokens || 0
      tab.contextBudget = ev.budgetTokens || 0
      break

    case 'stats':
      // Run telemetry: cumulative tokens sent/received this run. The reported
      // totals now cover everything streamed so far, so the live chars
      // estimate resets.
      tab.statsSent = ev.sentTokens || 0
      tab.statsRecv = ev.recvTokens || 0
      tab.statsRecvChars = 0
      tab.statsEstimated = !!ev.estimated
      break

    case 'message_stop':
      updateLastAssistantMessage(tabId, (msg) => {
        msg.isStreaming = false
      })
      // Quiet plan mode delivers the whole plan as one delta after its round
      // was already counted — drop the uncounted-chars estimate at stream end.
      tab.statsRecvChars = 0
      break

    case 'activity':
      // Helper models at work (delegate worker, summarizer, compactor, image
      // model) — one live ticker line; empty text clears it.
      if (ev.text) {
        setTabStatus(tabId, 'tool_use')
        tab.workerActivity = ev.text
      } else {
        tab.workerActivity = ''
      }
      break

    case 'plan_progress':
      // Quiet planning: the investigation isn't streamed — only this ticker
      // line updates, and the finished plan arrives as one message at the end.
      setTabStatus(tabId, 'tool_use')
      tab.workerActivity = `planning: ${ev.text || ''}`
      break

    case 'notice':
      if (ev.text) {
        addMessage(tabId, {
          role: 'system',
          content: ev.text,
          toolUse: [],
          timestamp: Date.now(),
          isStreaming: false,
        })
      }
      break

    case 'permission_request':
      usePermissions().set(tabId, {
        reqId: ev.reqId || '',
        toolName: ev.toolName || '',
        toolInput: ev.toolInput || '',
      })
      break

    case 'ask_user': {
      // The model asked structured questions via the ask_user tool — render
      // exactly what it sent; the Go loop blocks until AgentAskUserReply.
      try {
        const parsed = JSON.parse(ev.toolInput || '{}')
        if (Array.isArray(parsed.questions) && parsed.questions.length > 0) {
          useAsks().set(tabId, { reqId: ev.reqId || '', questions: parsed.questions })
        }
      } catch {
        // malformed payload — ignore; the model will see the run continue
      }
      break
    }

    case 'done':
      updateLastAssistantMessage(tabId, (msg) => {
        msg.isStreaming = false
      })
      tab.workerActivity = ''
      if (tab.runStartedAt) tab.runElapsedMs = Date.now() - tab.runStartedAt
      useAsks().clear(tabId)
      setTabStatus(tabId, 'done')
      setTimeout(() => {
        const t = getTab(tabId)
        if (t && t.status === 'done') setTabStatus(tabId, 'idle')
      }, 3000)
      break

    case 'error':
      updateLastAssistantMessage(tabId, (msg) => {
        msg.isStreaming = false
      })
      tab.workerActivity = ''
      if (tab.runStartedAt) tab.runElapsedMs = Date.now() - tab.runStartedAt
      useAsks().clear(tabId)
      addMessage(tabId, {
        role: 'system',
        content: `Error: ${ev.error || 'unknown error'}`,
        toolUse: [],
        timestamp: Date.now(),
        isStreaming: false,
      })
      setTabStatus(tabId, 'error')
      break
  }
}
