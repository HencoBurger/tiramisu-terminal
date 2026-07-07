<script setup lang="ts">
import { ref, computed, watch } from 'vue'
import type { TabState } from '../types/session'
import type { main } from '../../wailsjs/go/models'
import { useTabs } from '../composables/useTabs'
import { useConfig } from '../composables/useConfig'
import { useAgent } from '../composables/useAgent'

const props = defineProps<{ tab: TabState }>()
const { setTabProvider, setTabModel, setTabWorkerModel, setTabImageModel, setTabEffort } = useTabs()
const { globalConfig } = useConfig()
const { agentStop, listProviderModels } = useAgent()

const claudeModels = [
  { id: '', name: 'Default' },
  { id: 'sonnet', name: 'Sonnet' },
  { id: 'opus', name: 'Opus' },
  { id: 'haiku', name: 'Haiku' },
]

const provider = computed(() => props.tab.provider || 'claude')
const providers = computed(() =>
  globalConfig.value.enabledProviders?.length
    ? globalConfig.value.enabledProviders
    : ['claude', 'ollama', 'openrouter'],
)

const nativeModels = ref<main.ModelInfo[]>([])
const loading = ref(false)
const loadError = ref('')

async function loadModels(p: string) {
  if (p === 'claude') {
    nativeModels.value = []
    loadError.value = ''
    return
  }
  loading.value = true
  loadError.value = ''
  try {
    nativeModels.value = await listProviderModels(p)
  } catch (e: any) {
    loadError.value = e?.message || String(e)
    nativeModels.value = []
  } finally {
    loading.value = false
  }
}

watch(provider, (p) => loadModels(p), { immediate: true })

function label(p: string) {
  return p.charAt(0).toUpperCase() + p.slice(1)
}

function onProviderChange(e: Event) {
  const p = (e.target as HTMLSelectElement).value
  // Switching provider resets the native conversation — context can't carry across.
  agentStop(props.tab.id).catch(() => {})
  setTabProvider(props.tab.id, p === 'claude' ? '' : p)
  setTabModel(props.tab.id, '') // clear; pick a model for the new provider
  setTabWorkerModel(props.tab.id, '')
  setTabImageModel(props.tab.id, '')
  setTabEffort(props.tab.id, '')
}

function onModelChange(e: Event) {
  setTabModel(props.tab.id, (e.target as HTMLSelectElement).value)
  // Effort support varies per model — reset so a stale level isn't sent silently.
  setTabEffort(props.tab.id, '')
}

function onWorkerChange(e: Event) {
  setTabWorkerModel(props.tab.id, (e.target as HTMLSelectElement).value)
}

function onImageModelChange(e: Event) {
  setTabImageModel(props.tab.id, (e.target as HTMLSelectElement).value)
}

// Vision-capable models first in the image-model picker (OpenRouter reports
// modality; for Ollama the list is unfiltered since it doesn't).
const visionModels = computed(() => {
  const withVision = nativeModels.value.filter((m: any) => m.supportsImages)
  return withVision.length > 0 ? withVision : nativeModels.value
})

const effortLevels = ['minimal', 'low', 'medium', 'high', 'xhigh']

// Show the effort selector when the selected model accepts the reasoning
// parameter (OpenRouter reports it; Ollama doesn't, so show it there always —
// models without reasoning simply ignore it).
const showEffort = computed(() => {
  if (provider.value === 'ollama') return !!props.tab.model
  const m = nativeModels.value.find((x: any) => x.id === props.tab.model) as any
  return !!m?.supportsReasoning
})

function onEffortChange(e: Event) {
  setTabEffort(props.tab.id, (e.target as HTMLSelectElement).value)
}
</script>

<template>
  <div class="flex items-center gap-1">
    <select
      :value="provider"
      class="select select-ghost select-xs text-xs h-5 min-h-0 pl-1 pr-5"
      title="Chat provider"
      @change="onProviderChange"
    >
      <option v-for="p in providers" :key="p" :value="p">{{ label(p) }}</option>
    </select>

    <!-- Claude: static model aliases -->
    <select
      v-if="provider === 'claude'"
      :value="tab.model"
      class="select select-ghost select-xs text-xs h-5 min-h-0 pl-1 pr-5"
      title="Model"
      @change="onModelChange"
    >
      <option v-for="m in claudeModels" :key="m.id" :value="m.id">{{ m.name }}</option>
    </select>

    <!-- Native: models fetched from the provider -->
    <template v-else>
      <span v-if="loading" class="loading loading-spinner loading-xs" />
      <select
        v-else-if="!loadError"
        :value="tab.model"
        class="select select-ghost select-xs text-xs h-5 min-h-0 pl-1 pr-5 max-w-[14rem]"
        title="Model"
        @change="onModelChange"
      >
        <option value="">Select model…</option>
        <option v-for="m in nativeModels" :key="m.id" :value="m.id">{{ m.name }}</option>
      </select>
      <span v-else class="text-error text-xs cursor-help" :title="loadError">⚠ models unavailable</span>

      <!-- Worker (sub-agent) model for the delegate tool -->
      <template v-if="!loading && !loadError">
        <span class="text-xs opacity-40">worker</span>
        <select
          :value="tab.workerModel || ''"
          class="select select-ghost select-xs text-xs h-5 min-h-0 pl-1 pr-5 max-w-[12rem]"
          title="Worker (sub-agent) model used by the delegate tool"
          @change="onWorkerChange"
        >
          <option value="">(same as main)</option>
          <option v-for="m in nativeModels" :key="m.id" :value="m.id">{{ m.name }}</option>
        </select>

        <span class="text-xs opacity-40">vision</span>
        <select
          :value="tab.imageModel || ''"
          class="select select-ghost select-xs text-xs h-5 min-h-0 pl-1 pr-5 max-w-[12rem]"
          title="Image model: describes attached images for the main model when the main model has no image input"
          @change="onImageModelChange"
        >
          <option value="">(none)</option>
          <option v-for="m in visionModels" :key="m.id" :value="m.id">{{ m.name }}</option>
        </select>

        <template v-if="showEffort">
          <span class="text-xs opacity-40">effort</span>
          <select
            :value="tab.effort || ''"
            class="select select-ghost select-xs text-xs h-5 min-h-0 pl-1 pr-5"
            title="Reasoning effort for the main model (which levels work depends on the model — e.g. GLM 5.2 supports high and xhigh)"
            @change="onEffortChange"
          >
            <option value="">default</option>
            <option v-for="lvl in effortLevels" :key="lvl" :value="lvl">{{ lvl }}</option>
          </select>
        </template>
      </template>
    </template>
  </div>
</template>
