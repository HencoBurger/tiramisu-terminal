import {
  AgentStart,
  AgentSend,
  AgentStop,
  AgentPermissionDecision,
  ListProviderModels,
  SetProviderKey,
  HasProviderKey,
  DeleteProviderKey,
  LoadAgentSessionHistory,
  DeleteAgentHistory,
} from '../../wailsjs/go/main/App'

// Thin wrapper over the native chat runtime bindings (mirrors useSession.ts for the
// Claude path). Responses arrive asynchronously via the 'agent:event' Wails event.
export function useAgent() {
  async function agentStart(tabId: string, provider: string, model: string, workerModel: string, imageModel: string, workDir: string, prompt: string, images: string[] = [], mode = 'build', effort = '') {
    await AgentStart(tabId, provider, model, workerModel, imageModel, workDir, prompt, images, mode, effort)
  }
  async function agentSend(tabId: string, provider: string, model: string, workerModel: string, imageModel: string, workDir: string, prompt: string, images: string[] = [], mode = 'build', effort = '') {
    await AgentSend(tabId, provider, model, workerModel, imageModel, workDir, prompt, images, mode, effort)
  }
  async function agentStop(tabId: string) {
    await AgentStop(tabId)
  }
  async function agentPermissionDecision(reqId: string, approved: boolean) {
    await AgentPermissionDecision(reqId, approved)
  }

  return {
    agentStart,
    agentSend,
    agentStop,
    agentPermissionDecision,
    listProviderModels: ListProviderModels,
    setProviderKey: SetProviderKey,
    hasProviderKey: HasProviderKey,
    deleteProviderKey: DeleteProviderKey,
    loadAgentSessionHistory: LoadAgentSessionHistory,
    deleteAgentHistory: DeleteAgentHistory,
  }
}
