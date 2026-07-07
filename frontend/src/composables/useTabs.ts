import { ref, computed } from 'vue'
import { useConfig } from './useConfig'
import type { TabState, ChatMessage, SessionStatus, TabConfig, TabType, ConvMode } from '../types/session'

const tabs = ref<TabState[]>([])
const activeTabId = ref<string>('')

let tabCounter = 0

function generateId(): string {
  return `tab-${Date.now()}-${++tabCounter}`
}

function generateMessageId(): string {
  return `msg-${Date.now()}-${Math.random().toString(36).slice(2, 9)}`
}

export function useTabs() {
  const activeTab = computed(() =>
    tabs.value.find(t => t.id === activeTabId.value) ?? null
  )

  function addTab(workDir = '', name = '', type: TabType = 'chat'): TabState {
    const id = generateId()
    const tab: TabState = {
      id,
      name: name || `Tab ${tabs.value.length + 1}`,
      workDir: workDir || useConfig().windowSession.value?.defaultWorkDir || '',
      sessionId: '',
      status: 'idle',
      messages: [],
      totalCost: 0,
      soundOverride: '',
      profileId: '',
      mode: 'build',
      model: '',
      provider: '',
      workerModel: '',
      imageModel: '',
      effort: '',
      type,
      activity: false,
      openFiles: [],
      activeFile: '',
    }
    tabs.value.push(tab)
    activeTabId.value = id
    return tab
  }

  function removeTab(id: string) {
    const idx = tabs.value.findIndex(t => t.id === id)
    if (idx === -1) return

    tabs.value.splice(idx, 1)

    if (activeTabId.value === id) {
      if (tabs.value.length > 0) {
        const newIdx = Math.min(idx, tabs.value.length - 1)
        activeTabId.value = tabs.value[newIdx].id
      } else {
        activeTabId.value = ''
      }
    }
  }

  function setActiveTab(id: string) {
    activeTabId.value = id
  }

  function moveTab(id: string, toIndex: number) {
    const from = tabs.value.findIndex(t => t.id === id)
    if (from === -1 || toIndex < 0 || toIndex >= tabs.value.length || from === toIndex) return
    const [tab] = tabs.value.splice(from, 1)
    tabs.value.splice(toIndex, 0, tab)
  }

  function renameTab(id: string, name: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.name = name
  }

  function getTab(id: string): TabState | undefined {
    return tabs.value.find(t => t.id === id)
  }

  function setTabStatus(id: string, status: SessionStatus) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.status = status
  }

  function setTabSessionId(id: string, sessionId: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.sessionId = sessionId
  }

  function setTabWorkDir(id: string, workDir: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.workDir = workDir
  }

  function setTabProfile(id: string, profileId: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.profileId = profileId
  }

  function setTabMode(id: string, mode: ConvMode) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.mode = mode
  }

  function setTabModel(id: string, model: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.model = model
  }

  function setTabProvider(id: string, provider: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.provider = provider
  }

  function setTabWorkerModel(id: string, workerModel: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.workerModel = workerModel
  }

  function setTabImageModel(id: string, imageModel: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.imageModel = imageModel
  }

  function setTabEffort(id: string, effort: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.effort = effort
  }

  function setTabActivity(id: string, active: boolean) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.activity = active
  }

  function setTabOpenFiles(id: string, openFiles: string[], activeFile: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) {
      tab.openFiles = openFiles
      tab.activeFile = activeFile
    }
  }

  function setTabInitialCommand(id: string, command: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.initialCommand = command
  }

  function addMessage(tabId: string, msg: Omit<ChatMessage, 'id'>): ChatMessage {
    const tab = tabs.value.find(t => t.id === tabId)
    if (!tab) throw new Error(`Tab ${tabId} not found`)
    const message: ChatMessage = { ...msg, id: generateMessageId() }
    tab.messages.push(message)
    return message
  }

  function updateLastAssistantMessage(tabId: string, updater: (msg: ChatMessage) => void) {
    const tab = tabs.value.find(t => t.id === tabId)
    if (!tab) return
    for (let i = tab.messages.length - 1; i >= 0; i--) {
      if (tab.messages[i].role === 'assistant') {
        updater(tab.messages[i])
        return
      }
    }
  }

  function autoNameTab(id: string, prompt: string) {
    const tab = tabs.value.find(t => t.id === id)
    if (!tab) return
    // Only auto-name if still has default name pattern "Tab N"
    if (!/^Tab \d+$/.test(tab.name)) return
    const truncated = prompt.trim().slice(0, 30)
    tab.name = truncated.length < prompt.trim().length ? truncated + '…' : truncated
  }

  function setTabCost(id: string, cost: number) {
    const tab = tabs.value.find(t => t.id === id)
    if (tab) tab.totalCost = cost
  }

  function getTabConfigs(): TabConfig[] {
    return tabs.value.map(t => ({
      id: t.id,
      name: t.name,
      workDir: t.workDir,
      sessionId: t.sessionId,
      soundOverride: t.soundOverride,
      profileId: t.profileId,
      model: t.model,
      provider: t.provider,
      workerModel: t.workerModel,
      imageModel: t.imageModel,
      effort: t.effort,
      type: t.type,
      openFiles: t.openFiles,
      activeFile: t.activeFile,
    }))
  }

  function restoreTabs(configs: TabConfig[]) {
    const seen = new Set<string>()
    for (const cfg of configs) {
      if (seen.has(cfg.id)) continue
      seen.add(cfg.id)
      const tab: TabState = {
        id: cfg.id,
        name: cfg.name,
        workDir: cfg.workDir,
        sessionId: cfg.sessionId,
        status: 'idle',
        messages: [],
        totalCost: 0,
        soundOverride: cfg.soundOverride,
        profileId: cfg.profileId || '',
        mode: 'build',
        model: cfg.model || '',
        provider: cfg.provider || '',
        workerModel: cfg.workerModel || '',
        imageModel: cfg.imageModel || '',
        effort: cfg.effort || '',
        type: cfg.type || 'chat',
        activity: false,
        openFiles: cfg.openFiles || [],
        activeFile: cfg.activeFile || '',
      }
      tabs.value.push(tab)
    }
    if (tabs.value.length > 0 && !activeTabId.value) {
      activeTabId.value = tabs.value[0].id
    }
  }

  return {
    tabs,
    activeTabId,
    activeTab,
    addTab,
    removeTab,
    setActiveTab,
    moveTab,
    renameTab,
    autoNameTab,
    getTab,
    setTabStatus,
    setTabSessionId,
    setTabWorkDir,
    setTabProfile,
    setTabMode,
    setTabModel,
    setTabProvider,
    setTabWorkerModel,
    setTabImageModel,
    setTabEffort,
    setTabActivity,
    setTabOpenFiles,
    setTabInitialCommand,
    addMessage,
    updateLastAssistantMessage,
    setTabCost,
    getTabConfigs,
    restoreTabs,
  }
}
