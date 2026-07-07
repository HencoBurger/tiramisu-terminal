<script setup lang="ts">
import { ref, watch, nextTick, computed, onUnmounted } from 'vue'
import type { TabState, ConvMode } from '../types/session'
import { useSession } from '../composables/useSession'
import { useTabs } from '../composables/useTabs'
import { useConfig } from '../composables/useConfig'
import { useAgent } from '../composables/useAgent'
import { usePermissions } from '../composables/usePermissions'
import { useAsks } from '../composables/useAsks'
import { slashCommands } from '../types/slashCommands'
import { RunGitDiff } from '../../wailsjs/go/main/App'
import MessageBubble from './MessageBubble.vue'
import AskUserForm from './AskUserForm.vue'
import InlineReply from './InlineReply.vue'
import InputBar from './InputBar.vue'
import WorkDirPicker from './WorkDirPicker.vue'
import ProviderModelPicker from './ProviderModelPicker.vue'

const props = defineProps<{
  tab: TabState
}>()

const { startSession, sendMessage, resumeSession, stopSession } = useSession()
const { addMessage, setTabStatus, setTabWorkDir, setTabProfile, setTabMode, setTabModel, autoNameTab, renameTab } = useTabs()
const { effectiveConfig, maybeSetDefaultWorkDir } = useConfig()
const { agentStart, agentSend, agentStop, agentPermissionDecision, deleteAgentHistory } = useAgent()
const { pending: pendingPerms, clear: clearPerm } = usePermissions()
const { pending: pendingAsks } = useAsks()

const modeDescriptions: Record<ConvMode, string> = {
  build: 'The assistant has full tools and can make changes.',
  plan: 'Read-only — the assistant investigates and presents an implementation plan. Switch back to Build to approve it.',
  brainstorm: 'Exploring — read-only except docs/. The discussion is captured into a design doc, and a tech spec once you ask how to build it.',
}

function setMode(mode: ConvMode) {
  if (props.tab.mode === mode) return
  setTabMode(props.tab.id, mode)
  addMessage(props.tab.id, {
    role: 'system',
    content: `Switched to **${mode}** mode. ${modeDescriptions[mode]}`,
    toolUse: [],
    timestamp: Date.now(),
    isStreaming: false,
  })
}

function permFor() {
  return pendingPerms[props.tab.id]
}
function approvePermission() {
  const req = permFor()
  if (!req) return
  agentPermissionDecision(req.reqId, true).catch(() => {})
  clearPerm(props.tab.id)
}
function denyPermission() {
  const req = permFor()
  if (!req) return
  agentPermissionDecision(req.reqId, false).catch(() => {})
  clearPerm(props.tab.id)
}

const profiles = computed(() => effectiveConfig.value.profiles || [])

// Label for assistant messages: the actual model/provider, not always "Claude".
const assistantLabel = computed(() => {
  const p = props.tab.provider || 'claude'
  if (p === 'claude') return 'Claude'
  return props.tab.model || p.charAt(0).toUpperCase() + p.slice(1)
})

const emit = defineEmits<{
  command: [action: string]
}>()

const messagesContainer = ref<HTMLElement>()
const showWorkDirPicker = ref(false)
const error = ref('')
const pendingMessage = ref('')

const needsWorkDir = computed(() => !props.tab.workDir)
const isBusy = computed(() => props.tab.status === 'thinking' || props.tab.status === 'tool_use')

const inputPlaceholder = computed(() => {
  if (needsWorkDir.value) return 'Select a working directory first...'
  if (isBusy.value) return 'Working… type a follow-up and it will send when this finishes'
  return undefined
})

// Context meter (native runtime): tokens used vs. the budget where older turns
// get summarized/pruned. Hidden until the first usage event arrives.
const contextPct = computed(() => {
  const used = props.tab.contextUsed || 0
  const budget = props.tab.contextBudget || 0
  if (!budget) return 0
  return Math.min(100, Math.round((used / budget) * 100))
})
const contextMeterClass = computed(() => {
  if (contextPct.value >= 90) return 'bg-error'
  if (contextPct.value >= 70) return 'bg-warning'
  return 'bg-success'
})
function fmtTokens(n: number): string {
  if (n >= 1000) return (n / 1000).toFixed(n >= 10000 ? 0 : 1) + 'k'
  return String(n)
}

// Run stats strip: tokens sent ↑ / received ↓ and elapsed time for the
// current/last run, ticking once a second while the AI is working.
const nowTick = ref(Date.now())
let tickTimer: ReturnType<typeof setInterval> | undefined
watch(isBusy, (busy) => {
  if (busy && !tickTimer) {
    nowTick.value = Date.now()
    tickTimer = setInterval(() => { nowTick.value = Date.now() }, 1000)
  } else if (!busy && tickTimer) {
    clearInterval(tickTimer)
    tickTimer = undefined
  }
}, { immediate: true })
onUnmounted(() => { if (tickTimer) clearInterval(tickTimer) })

// A new run counts and times from zero.
function beginRunStats() {
  const t = props.tab
  t.runStartedAt = Date.now()
  t.runElapsedMs = 0
  t.statsSent = 0
  t.statsRecv = 0
  t.statsRecvChars = 0
  t.statsEstimated = false
}

const runElapsed = computed(() => {
  if (!props.tab.runStartedAt) return 0
  if (isBusy.value) return Math.max(0, nowTick.value - props.tab.runStartedAt)
  return props.tab.runElapsedMs || 0
})
// Received = last reported total + a live chars/4 estimate of what has
// streamed in since (corrected each time real usage arrives).
const runRecvTokens = computed(() => (props.tab.statsRecv || 0) + Math.round((props.tab.statsRecvChars || 0) / 4))
const showRunStats = computed(() => !!props.tab.runStartedAt && (isBusy.value || (props.tab.runElapsedMs || 0) > 0))
const runStatsTooltip = computed(() => {
  const approx = props.tab.statsEstimated ? '~' : ''
  const state = isBusy.value ? 'working for' : 'finished in'
  return `This run: ${approx}${props.tab.statsSent || 0} tokens sent, ${approx}${runRecvTokens.value} received · ${state} ${fmtElapsed(runElapsed.value)}`
})
function fmtElapsed(ms: number): string {
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`
  return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`
}

const lastAssistantMessage = computed(() => {
  const msgs = props.tab.messages
  if (msgs.length === 0) return null
  const last = msgs[msgs.length - 1]
  if (last.role === 'assistant' && !last.isStreaming) return last
  return null
})

const showInlineReply = computed(() => {
  if (isBusy.value || needsWorkDir.value) return false
  return lastAssistantMessage.value !== null
})

// Auto-scroll on new messages
watch(
  () => props.tab.messages.length,
  async () => {
    await nextTick()
    scrollToBottom()
  }
)

// Also watch last message content for streaming updates
watch(
  () => {
    const msgs = props.tab.messages
    if (msgs.length === 0) return ''
    return msgs[msgs.length - 1].content
  },
  async () => {
    await nextTick()
    scrollToBottom()
  }
)

function scrollToBottom() {
  if (messagesContainer.value) {
    messagesContainer.value.scrollTop = messagesContainer.value.scrollHeight
  }
}

// Follow-ups typed while a run is active are queued (never dropped, never
// cancelling the run) and dispatched in order when the tab goes idle.
interface QueuedMessage {
  text: string
  images: string[]
  msgId: string
}
const messageQueue = ref<QueuedMessage[]>([])

async function handleSend(text: string, images: string[] = []) {
  if (needsWorkDir.value) {
    showWorkDirPicker.value = true
    return
  }

  error.value = ''

  // Images are only supported by the native runtime (vision models), not Claude CLI.
  const provider = props.tab.provider || 'claude'
  const sendImages = provider === 'claude' ? [] : images
  const busy = isBusy.value

  // Add the user message to the transcript immediately (marked queued if a run
  // is in flight) so what the user typed always shows in the order they sent it.
  const msg = addMessage(props.tab.id, {
    role: 'user',
    content: text,
    toolUse: [],
    timestamp: Date.now(),
    isStreaming: false,
    images: sendImages.length ? sendImages : undefined,
    queued: busy,
  })

  if (provider === 'claude' && images.length) {
    addMessage(props.tab.id, {
      role: 'system',
      content: 'Image attachments are only supported with Ollama/OpenRouter vision models, not Claude CLI — sent text only.',
      toolUse: [],
      timestamp: Date.now(),
      isStreaming: false,
    })
  }

  // Auto-name tab on first user message
  const userMessages = props.tab.messages.filter(m => m.role === 'user')
  if (userMessages.length === 1) {
    autoNameTab(props.tab.id, text || '(image)')
  }

  const item: QueuedMessage = { text, images: sendImages, msgId: msg.id }
  if (busy) {
    messageQueue.value.push(item)
    return
  }
  await dispatch(item)
}

// dispatch actually sends one message to the backend. Conversation mode
// (build/plan/brainstorm) is enforced backend-side on every path, so no
// prompt-prefix tricks are needed here.
async function dispatch(item: QueuedMessage) {
  const queuedMsg = props.tab.messages.find(m => m.id === item.msgId)
  if (queuedMsg) queuedMsg.queued = false

  const provider = props.tab.provider || 'claude'
  // Mark busy synchronously so the drain watcher won't fire the next queued
  // item until this run reports back as idle.
  setTabStatus(props.tab.id, 'thinking')
  beginRunStats()

  // Native providers (Ollama/OpenRouter) go through the agent runtime, not Claude CLI.
  if (provider !== 'claude') {
    const hasAssistant = props.tab.messages.some(m => m.role === 'assistant' && m.id !== item.msgId)
    try {
      const worker = props.tab.workerModel || ''
      const imageModel = props.tab.imageModel || ''
      if (hasAssistant) {
        await agentSend(props.tab.id, provider, props.tab.model, worker, imageModel, props.tab.workDir, item.text, item.images, props.tab.mode, props.tab.effort || '')
      } else {
        await agentStart(props.tab.id, provider, props.tab.model, worker, imageModel, props.tab.workDir, item.text, item.images, props.tab.mode, props.tab.effort || '')
      }
    } catch (e: any) {
      error.value = e?.message || String(e)
      setTabStatus(props.tab.id, 'error')
    }
    return
  }

  const model = props.tab.model

  try {
    if (props.tab.sessionId) {
      try {
        await sendMessage(props.tab.id, item.text, props.tab.profileId, model, props.tab.mode)
      } catch {
        // Go session map lost (e.g. after restart) — resume with stored sessionId
        await resumeSession(props.tab.id, props.tab.workDir, props.tab.sessionId, item.text, props.tab.profileId, model, props.tab.mode)
      }
    } else {
      await startSession(props.tab.id, props.tab.workDir, item.text, props.tab.profileId, model, props.tab.mode)
    }
  } catch (e: any) {
    const msg = e?.message || String(e)
    if (msg.includes('no such file or directory') || msg.includes('does not exist')) {
      error.value = `Directory "${props.tab.workDir}" no longer exists. Please choose a new working directory.`
      pendingMessage.value = item.text
      showWorkDirPicker.value = true
    } else {
      error.value = msg
    }
    setTabStatus(props.tab.id, 'error')
  }
}

// Drain the queue when the tab leaves the busy state: send the next follow-up.
// dispatch() flips the tab back to busy, so items go out one at a time in order.
// After an error we hold (don't cascade) — the queued text stays visible and a
// later successful turn drains it.
watch(isBusy, (busy) => {
  if (busy || props.tab.status === 'error' || messageQueue.value.length === 0) return
  const next = messageQueue.value.shift()!
  nextTick(() => dispatch(next))
})

// Drop any queued follow-ups (called on stop/clear so they don't fire later).
function clearQueue() {
  for (const item of messageQueue.value) {
    const m = props.tab.messages.find(x => x.id === item.msgId)
    if (m) m.queued = false
  }
  messageQueue.value = []
}

function handleWorkDirSelect(dir: string) {
  setTabWorkDir(props.tab.id, dir)
  maybeSetDefaultWorkDir(dir)
  error.value = ''

  // Retry the pending message with the new directory
  if (pendingMessage.value) {
    const text = pendingMessage.value
    pendingMessage.value = ''
    nextTick(async () => {
      try {
        setTabStatus(props.tab.id, 'thinking')
        beginRunStats()
        if (props.tab.sessionId) {
          await resumeSession(props.tab.id, dir, props.tab.sessionId, text, props.tab.profileId, props.tab.model, props.tab.mode)
        } else {
          await startSession(props.tab.id, dir, text, props.tab.profileId, props.tab.model, props.tab.mode)
        }
      } catch (e: any) {
        error.value = e?.message || String(e)
        setTabStatus(props.tab.id, 'error')
      }
    })
  }
}

async function handleCommand(action: string) {
  switch (action) {
    case 'clear':
      clearQueue()
      props.tab.messages.splice(0)
      if ((props.tab.provider || 'claude') !== 'claude') {
        agentStop(props.tab.id).catch(() => {})
        deleteAgentHistory(props.tab.id).catch(() => {})
      }
      props.tab.runStartedAt = 0
      props.tab.runElapsedMs = 0
      setTabStatus(props.tab.id, 'idle')
      break
    case 'stop':
      clearQueue()
      if ((props.tab.provider || 'claude') === 'claude') stopSession(props.tab.id).catch(() => {})
      else agentStop(props.tab.id).catch(() => {})
      if (isBusy.value && props.tab.runStartedAt) {
        props.tab.runElapsedMs = Date.now() - props.tab.runStartedAt
      }
      setTabStatus(props.tab.id, 'idle')
      break
    case 'workdir':
      showWorkDirPicker.value = true
      break
    case 'rename': {
      const name = prompt('Rename tab:', props.tab.name)
      if (name) renameTab(props.tab.id, name)
      break
    }
    case 'plan':
      setMode(props.tab.mode === 'plan' ? 'build' : 'plan')
      break
    case 'brainstorm':
      setMode(props.tab.mode === 'brainstorm' ? 'build' : 'brainstorm')
      break
    case 'help': {
      const lines = slashCommands.map(c => `- \`${c.name}\` — ${c.description}`)
      addMessage(props.tab.id, {
        role: 'system',
        content: '**Available Commands**\n\n' + lines.join('\n'),
        toolUse: [],
        timestamp: Date.now(),
        isStreaming: false,
      })
      break
    }
    case 'status': {
      const t = props.tab
      const lines = [
        `**Session Status**`,
        `- **Tab:** ${t.name}`,
        `- **Work Dir:** \`${t.workDir || '(none)'}\``,
        `- **Session ID:** \`${t.sessionId || '(none)'}\``,
        `- **Status:** ${t.status}`,
        `- **Messages:** ${t.messages.length}`,
        `- **Cost:** $${t.totalCost.toFixed(4)}`,
        `- **Mode:** ${t.mode}`,
        `- **Model:** ${t.model || '(default)'}`,
      ]
      addMessage(props.tab.id, {
        role: 'system',
        content: lines.join('\n'),
        toolUse: [],
        timestamp: Date.now(),
        isStreaming: false,
      })
      break
    }
    case 'diff': {
      if (!props.tab.workDir) {
        addMessage(props.tab.id, {
          role: 'system',
          content: 'No working directory set. Use `/workdir` first.',
          toolUse: [],
          timestamp: Date.now(),
          isStreaming: false,
        })
        break
      }
      try {
        const diff = await RunGitDiff(props.tab.workDir)
        addMessage(props.tab.id, {
          role: 'system',
          content: diff
            ? '**Git Diff**\n\n```diff\n' + diff + '\n```'
            : 'No changes detected (working tree clean).',
          toolUse: [],
          timestamp: Date.now(),
          isStreaming: false,
        })
      } catch (e: any) {
        addMessage(props.tab.id, {
          role: 'system',
          content: `Git diff failed: ${e?.message || String(e)}`,
          toolUse: [],
          timestamp: Date.now(),
          isStreaming: false,
        })
      }
      break
    }
    case 'model': {
      const choice = prompt('Enter model (sonnet, opus, haiku, or empty for default):')
      if (choice === null) break // cancelled
      const model = choice.trim().toLowerCase()
      const valid = ['sonnet', 'opus', 'haiku', '']
      if (!valid.includes(model)) {
        addMessage(props.tab.id, {
          role: 'system',
          content: `Invalid model "${model}". Choose: sonnet, opus, haiku, or empty for default.`,
          toolUse: [],
          timestamp: Date.now(),
          isStreaming: false,
        })
        break
      }
      setTabModel(props.tab.id, model)
      addMessage(props.tab.id, {
        role: 'system',
        content: model
          ? `Model switched to **${model}**. Next message will use this model.`
          : 'Model reset to **default**.',
        toolUse: [],
        timestamp: Date.now(),
        isStreaming: false,
      })
      break
    }
    case 'compact': {
      // Clear local messages and send a summarization prompt
      props.tab.messages.splice(0)
      const compactPrompt = 'Please provide a brief summary of our conversation so far, highlighting key decisions, changes made, and any pending items.'
      try {
        if (props.tab.sessionId) {
          await resumeSession(props.tab.id, props.tab.workDir, props.tab.sessionId, compactPrompt, props.tab.profileId, props.tab.model)
        } else {
          addMessage(props.tab.id, {
            role: 'system',
            content: 'No active session to compact.',
            toolUse: [],
            timestamp: Date.now(),
            isStreaming: false,
          })
        }
      } catch (e: any) {
        addMessage(props.tab.id, {
          role: 'system',
          content: `Compact failed: ${e?.message || String(e)}`,
          toolUse: [],
          timestamp: Date.now(),
          isStreaming: false,
        })
      }
      break
    }
    default:
      // Bubble up to App.vue for global commands (new, sessions, settings, debug)
      emit('command', action)
      break
  }
}
</script>

<template>
  <div class="flex flex-col h-full">
    <!-- Work dir + profile indicator -->
    <div class="px-3 py-1 text-xs text-base-content/50 bg-base-200 border-b border-base-300 flex items-center gap-2">
      <span v-if="tab.workDir" class="font-mono">{{ tab.workDir }}</span>
      <div class="join" title="Conversation mode: Build = full tools · Plan = read-only, produce a plan · Brainstorm = capture the discussion into design docs">
        <button
          v-for="m in (['build', 'plan', 'brainstorm'] as ConvMode[])"
          :key="m"
          class="btn btn-xs join-item capitalize"
          :class="tab.mode === m
            ? (m === 'build' ? 'btn-primary' : m === 'plan' ? 'btn-warning' : 'btn-info')
            : 'btn-ghost'"
          @click="setMode(m)"
        >{{ m }}</button>
      </div>
      <ProviderModelPicker :tab="tab" />
      <select
        v-if="profiles.length > 0"
        :value="tab.profileId"
        class="select select-ghost select-xs text-xs h-5 min-h-0 pl-1 pr-5"
        @change="setTabProfile(tab.id, ($event.target as HTMLSelectElement).value)"
      >
        <option value="">Default profile</option>
        <option v-for="p in profiles" :key="p.id" :value="p.id">{{ p.name }}</option>
      </select>
      <span class="ml-auto flex items-center gap-3">
        <span
          v-if="showRunStats"
          class="flex items-center gap-1.5 tabular-nums"
          :title="runStatsTooltip"
        >
          <span>↑{{ (tab.statsEstimated ? '~' : '') + fmtTokens(tab.statsSent || 0) }}</span>
          <span>↓{{ (tab.statsEstimated ? '~' : '') + fmtTokens(runRecvTokens) }}</span>
          <span>{{ fmtElapsed(runElapsed) }}</span>
        </span>
        <span
          v-if="tab.contextBudget"
          class="flex items-center gap-1.5"
          :title="`Context: ~${tab.contextUsed} of ${tab.contextBudget} tokens used before auto-compaction`"
        >
          <span class="w-16 h-1.5 bg-base-300 rounded-full overflow-hidden inline-block">
            <span class="block h-full rounded-full transition-all" :class="contextMeterClass" :style="{ width: contextPct + '%' }"></span>
          </span>
          <span class="tabular-nums">{{ fmtTokens(tab.contextUsed || 0) }}/{{ fmtTokens(tab.contextBudget) }}</span>
        </span>
        <span v-if="tab.totalCost > 0">${{ tab.totalCost.toFixed(4) }}</span>
      </span>
    </div>

    <!-- Messages -->
    <div ref="messagesContainer" class="flex-1 overflow-y-auto p-4 space-y-4">
      <div v-if="tab.messages.length === 0" class="flex items-center justify-center h-full">
        <div class="text-center text-base-content/30">
          <p class="text-lg mb-2">No messages yet</p>
          <p v-if="needsWorkDir" class="text-sm">
            Select a working directory to get started
            <button class="btn btn-sm btn-outline ml-2" @click="showWorkDirPicker = true">
              Choose Directory
            </button>
          </p>
          <p v-else class="text-sm">Send a message to start a Claude session</p>
        </div>
      </div>

      <MessageBubble v-for="msg in tab.messages" :key="msg.id" :message="msg" :assistant-label="assistantLabel" />

      <!-- Inline reply for answering Claude's questions -->
      <InlineReply v-if="showInlineReply" :message="lastAssistantMessage!.content" @send="handleSend" />

      <!-- Thinking indicator -->
      <div v-if="isBusy && (tab.messages.length === 0 || !tab.messages[tab.messages.length - 1]?.isStreaming)" class="chat chat-start">
        <div class="chat-bubble">
          <span class="loading loading-dots loading-sm"></span>
          <span v-if="showRunStats" class="text-xs opacity-70 ml-2 tabular-nums">
            {{ fmtElapsed(runElapsed) }} · ↑{{ fmtTokens(tab.statsSent || 0) }} ↓{{ fmtTokens(runRecvTokens) }}
          </span>
        </div>
      </div>
    </div>

    <!-- Structured questions from the model (ask_user tool) -->
    <AskUserForm v-if="pendingAsks[tab.id]" :tab-id="tab.id" :request="pendingAsks[tab.id]" />

    <!-- Live activity ticker: delegate workers and quiet plan-mode progress -->
    <div
      v-if="isBusy && tab.workerActivity"
      class="px-3 py-1 text-xs bg-base-200 border-t border-base-300 flex items-center gap-2 text-base-content/60"
    >
      <span class="loading loading-dots loading-xs"></span>
      <code class="font-mono truncate">{{ tab.workerActivity }}</code>
    </div>

    <!-- Permission request (native agent tool gate) -->
    <div v-if="pendingPerms[tab.id]" class="px-3 py-2 bg-warning/15 border-t border-warning/40 text-sm">
      <div class="flex items-center gap-2 mb-1">
        <span class="font-semibold text-warning">Permission required</span>
        <span class="opacity-70">Run tool <code class="px-1 rounded bg-base-300">{{ pendingPerms[tab.id].toolName }}</code>?</span>
      </div>
      <pre class="text-xs bg-base-300/60 rounded p-2 overflow-x-auto max-h-32 mb-2">{{ pendingPerms[tab.id].toolInput }}</pre>
      <div class="flex gap-2">
        <button class="btn btn-success btn-xs" @click="approvePermission">Approve</button>
        <button class="btn btn-ghost btn-xs" @click="denyPermission">Deny</button>
      </div>
    </div>

    <!-- Error toast -->
    <div v-if="error" class="px-3 py-2 bg-error/20 text-error text-sm flex items-center gap-2">
      <span>{{ error }}</span>
      <button class="btn btn-ghost btn-xs" @click="error = ''">dismiss</button>
    </div>

    <!-- Input — stays enabled while busy; follow-ups queue and send in order. -->
    <InputBar
      :placeholder="inputPlaceholder"
      @send="handleSend"
      @command="handleCommand"
    />

    <WorkDirPicker
      :open="showWorkDirPicker"
      @update:open="showWorkDirPicker = $event"
      @select="handleWorkDirSelect"
    />
  </div>
</template>
