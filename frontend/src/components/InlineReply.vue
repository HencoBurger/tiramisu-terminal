<script setup lang="ts">
import { ref, computed, nextTick, onMounted, watch } from 'vue'

const props = defineProps<{
  message: string
}>()

const emit = defineEmits<{
  send: [message: string]
}>()

// One detected question, with any short bullet list that directly follows it
// offered as clickable choices.
interface QuestionBlock {
  text: string
  options: string[]
}

const answers = ref<string[]>([])
const dismissed = ref(false)
const firstInput = ref<HTMLInputElement>()

// Remove fenced code blocks and inline code so code (e.g. a `cond ? a : b` ternary)
// is never mistaken for a question/option.
function stripCode(text: string): string {
  return text
    .replace(/```[\s\S]*?```/g, ' ')
    .replace(/`[^`]*`/g, ' ')
}

function stripMarkdown(text: string): string {
  return text
    .replace(/\*\*(.+?)\*\*/g, '$1')
    .replace(/\*(.+?)\*/g, '$1')
    .replace(/__(.+?)__/g, '$1')
    .replace(/_(.+?)_/g, '$1')
    .replace(/`(.+?)`/g, '$1')
    .replace(/\[(.+?)\]\(.+?\)/g, '$1')
    .trim()
}

const listMarkerRe = /^(?:\d+[.)]\s*|[-•*]\s+)/

// extractQuestionBlocks finds real questions: whole lines ending in "?" (never
// mid-sentence fragments), each optionally followed by a short bullet list that
// reads as its answer choices. Only the last few are kept — models put their
// actual asks at the end of a message.
function extractQuestionBlocks(text: string): QuestionBlock[] {
  const lines = text.split('\n')
  const blocks: QuestionBlock[] = []
  const seen = new Set<string>()

  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i].trim()
    if (!raw) continue
    const clean = stripMarkdown(raw.replace(listMarkerRe, ''))
    if (!clean.endsWith('?') || clean.length < 8) continue

    // Collect an options list: consecutive bullets right after the question,
    // each short and not itself a question. Only 2–6 items read as "choices" —
    // anything else is prose and stays out of the UI.
    const options: string[] = []
    let j = i + 1
    for (; j < lines.length; j++) {
      const t = lines[j].trim()
      if (!t || !listMarkerRe.test(t)) break
      const opt = stripMarkdown(t.replace(listMarkerRe, ''))
      if (!opt || opt.endsWith('?') || opt.length > 60) break
      options.push(opt)
      if (options.length > 6) break
    }
    const useOptions = options.length >= 2 && options.length <= 6
    if (useOptions) i = j - 1 // consume the bullets so they aren't re-scanned

    if (!seen.has(clean)) {
      seen.add(clean)
      blocks.push({ text: clean, options: useOptions ? options : [] })
    }
  }

  // Keep the tail — the message's actual asks — never a wall of inputs.
  return blocks.slice(-4)
}

function isPermissionRequest(text: string): boolean {
  const lower = stripMarkdown(text).toLowerCase()
  if (/\b(approve|permission|allow|authorize)\b/.test(lower) &&
      /\b(could you|can you|would you|please|do you)\b/.test(lower)) {
    return true
  }
  if (/\b(shall i|should i|do you want me to|would you like me to|can i|may i)\b/.test(lower) &&
      /\b(proceed|continue|go ahead|create|write|delete|run|execute|install|update|modify)\b/.test(lower)) {
    return true
  }
  if (/\b(is that ok|sound good|look right|that work|go ahead)\b/.test(lower) &&
      /\?/.test(lower)) {
    return true
  }
  return false
}

const cleanMessage = computed(() => stripCode(props.message))
const blocks = computed(() => extractQuestionBlocks(cleanMessage.value))

// Simple approve/deny ask with at most one question: offer one-click Yes/No.
const quickMode = computed(() =>
  isPermissionRequest(cleanMessage.value) &&
  blocks.value.length <= 1 &&
  blocks.value.every(b => b.options.length === 0)
)

const visible = computed(() => !dismissed.value && (blocks.value.length > 0 || quickMode.value))

const answeredCount = computed(() => answers.value.filter(a => a.trim()).length)

function reset() {
  answers.value = blocks.value.map(() => '')
  dismissed.value = false
  nextTick(() => firstInput.value?.focus())
}

onMounted(reset)
watch(() => props.message, reset)

// Clicking a choice fills (or clears) that question's answer — visible and
// editable in the input, sent together with everything else.
function pickOption(qi: number, opt: string) {
  answers.value[qi] = answers.value[qi] === opt ? '' : opt
}

function handleKeydown(e: KeyboardEvent) {
  if (e.key === 'Enter' && !e.shiftKey) {
    e.preventDefault()
    send()
  }
}

// Quick Yes/No replies send immediately — approving shouldn't take two clicks.
function sendQuick(text: string) {
  emit('send', text)
  dismissed.value = true
}

function send() {
  const pairs: { q: string; a: string }[] = []
  blocks.value.forEach((b, i) => {
    const a = (answers.value[i] || '').trim()
    if (a) pairs.push({ q: b.text, a })
  })
  if (pairs.length === 0) return

  // A lone question gets a bare answer; multiple answers quote their questions
  // so the model can map each answer back to what it asked.
  const msg = blocks.value.length === 1
    ? pairs[0].a
    : pairs.map(p => `> ${p.q}\n\n${p.a}`).join('\n\n')

  emit('send', msg)
  dismissed.value = true
}
</script>

<template>
  <div v-if="visible" class="mt-3 max-w-2xl">
    <div class="rounded-lg border border-base-300 bg-base-200/60 p-3 space-y-3">
      <div class="flex items-center justify-between">
        <span class="text-xs font-semibold uppercase tracking-wide text-base-content/50">
          {{ quickMode ? 'Confirm' : blocks.length === 1 ? 'Question' : `Questions (${blocks.length})` }}
        </span>
        <button class="btn btn-ghost btn-xs" title="Dismiss — reply in the box below instead" @click="dismissed = true">✕</button>
      </div>

      <!-- One-click approve/deny for permission-style asks -->
      <div v-if="quickMode" class="space-y-2">
        <p v-if="blocks.length" class="text-sm text-base-content/80">{{ blocks[0].text }}</p>
        <div class="flex gap-2">
          <button class="btn btn-success btn-sm" @click="sendQuick('Yes, go ahead.')">Yes, go ahead</button>
          <button class="btn btn-error btn-outline btn-sm" @click="sendQuick('No, don\'t do that.')">No</button>
        </div>
      </div>

      <!-- Per-question answers -->
      <div v-else class="space-y-3">
        <div v-for="(b, i) in blocks" :key="'q-' + i" class="space-y-1.5">
          <p class="text-sm text-base-content/80">{{ b.text }}</p>
          <div v-if="b.options.length" class="flex flex-wrap gap-1.5">
            <button
              v-for="opt in b.options"
              :key="opt"
              class="btn btn-xs"
              :class="answers[i] === opt ? 'btn-primary' : 'btn-outline'"
              @click="pickOption(i, opt)"
            >
              {{ opt }}
            </button>
          </div>
          <input
            :ref="(el) => { if (i === 0) firstInput = el as HTMLInputElement }"
            v-model="answers[i]"
            type="text"
            :placeholder="b.options.length ? 'Pick an option above or type your own…' : 'Answer (leave blank to skip)…'"
            class="input input-bordered input-sm w-full"
            @keydown="handleKeydown"
          />
        </div>

        <div class="flex items-center gap-3">
          <button class="btn btn-primary btn-sm" :disabled="answeredCount === 0" @click="send">
            Send {{ answeredCount > 0 && blocks.length > 1 ? `${answeredCount} answer${answeredCount > 1 ? 's' : ''}` : '' }}
          </button>
          <span class="text-xs text-base-content/40">Enter ↵ sends · blank answers are skipped</span>
        </div>
      </div>
    </div>
  </div>
</template>
