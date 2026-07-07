<script setup lang="ts">
import { ref, computed, watch, nextTick } from 'vue'
import type { AskRequest } from '../composables/useAsks'
import { useAsks } from '../composables/useAsks'
import { AgentAskUserReply } from '../../wailsjs/go/main/App'

// Renders the exact questions/options the model supplied via the ask_user tool.
// The Go agent loop is blocked until we reply, so answering (or skipping)
// resumes the run.
const props = defineProps<{
  tabId: string
  request: AskRequest
}>()

const answers = ref<string[]>([])
const firstInput = ref<HTMLInputElement>()

watch(
  () => props.request,
  () => {
    answers.value = props.request.questions.map(() => '')
    nextTick(() => firstInput.value?.focus())
  },
  { immediate: true }
)

const answeredCount = computed(() => answers.value.filter(a => a.trim()).length)

// Clicking a choice fills (or clears) that question's answer — still editable.
function pickOption(i: number, opt: string) {
  answers.value[i] = answers.value[i] === opt ? '' : opt
}

function compose(): string {
  const qs = props.request.questions
  if (qs.length === 1) return (answers.value[0] || '').trim() || '(skipped)'
  return qs
    .map((q, i) => `> ${q.question}\n\n${(answers.value[i] || '').trim() || '(skipped)'}`)
    .join('\n\n')
}

function send() {
  if (answeredCount.value === 0) return
  const text = compose()
  useAsks().clear(props.tabId)
  AgentAskUserReply(props.request.reqId, text).catch(() => {})
}

function dismiss() {
  useAsks().clear(props.tabId)
  AgentAskUserReply(props.request.reqId, '').catch(() => {})
}

function handleKeydown(e: KeyboardEvent) {
  if (e.key === 'Enter' && !e.shiftKey) {
    e.preventDefault()
    send()
  }
}
</script>

<template>
  <div class="px-3 py-2 bg-info/10 border-t border-info/30 text-sm space-y-2">
    <div class="flex items-center justify-between">
      <span class="font-semibold text-info">
        {{ request.questions.length === 1 ? 'The model has a question' : `The model has ${request.questions.length} questions` }}
      </span>
      <button
        class="btn btn-ghost btn-xs"
        title="Skip — the model continues with its own assumptions"
        @click="dismiss"
      >Skip</button>
    </div>

    <div v-for="(q, i) in request.questions" :key="i" class="space-y-1">
      <p class="text-base-content/80">{{ q.question }}</p>
      <div v-if="q.options?.length" class="flex flex-wrap gap-1.5">
        <button
          v-for="opt in q.options"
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
        :placeholder="q.options?.length ? 'Pick an option above or type your own…' : 'Answer…'"
        class="input input-bordered input-sm w-full"
        @keydown="handleKeydown"
      />
    </div>

    <div class="flex items-center gap-3">
      <button class="btn btn-primary btn-sm" :disabled="answeredCount === 0" @click="send">
        Send answers
      </button>
      <span class="text-xs text-base-content/40">Enter ↵ sends · blank answers are sent as "(skipped)"</span>
    </div>
  </div>
</template>
