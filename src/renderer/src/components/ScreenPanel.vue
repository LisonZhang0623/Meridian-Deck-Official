<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { PanelsTopLeft, RefreshCw, X } from '@lucide/vue'
import type { ScreenSession } from '../../../shared/types'
import { openScreenTerminal, unwrap, workspaceRequest, type Workspace } from '../workbench'

const props = defineProps<{ session?: Workspace }>()
const emit = defineEmits<{ close: [] }>()
const api = window.sshTool
const request = props.session && workspaceRequest(props.session)
const ready = computed(() => !!request?.current() && props.session?.phase === 'connected')
const name = ref(''), error = ref('')
const busy = ref(false)
const sessions = ref<ScreenSession[]>([])
const terminating = ref<ScreenSession>()
const statusLabels: Record<string, string> = { detached: '可恢复', attached: '已附着', multi: '多用户', dead: '已失效', unreachable: '不可达' }

async function run(action: (id: string) => Promise<void>): Promise<void> {
  if (!request || !ready.value || busy.value) return
  busy.value = true
  error.value = ''
  try { await action(request.id) }
  catch (cause) { error.value = (cause as Error).message }
  finally { busy.value = false }
}
async function list(id: string): Promise<void> {
  const result = unwrap(await api.listScreen!(id))
  if (ready.value) sessions.value = result
}
watch(ready, connected => {
  if (connected) void run(list)
  else {
    sessions.value = []
    terminating.value = undefined
    error.value = ''
  }
}, { immediate: true })
async function create(): Promise<void> {
  await run(async id => {
    unwrap(await api.createScreen!(id, name.value.trim()))
    name.value = ''
    if (ready.value) await list(id)
  })
}
async function restore(item: ScreenSession): Promise<void> {
  const session = props.session
  if (session) await run(() => openScreenTerminal(session, item.id))
}
async function terminate(session: ScreenSession): Promise<void> {
  await run(async id => {
    unwrap(await api.terminateScreen!(id, session.id))
    terminating.value = undefined
    if (ready.value) await list(id)
  })
}
</script>

<template>
  <section id="sidebar-panel-screen" class="screen-panel" aria-label="Screen 会话" tabindex="-1" @keydown.esc="terminating && (terminating = undefined)">
    <div class="section-heading">
      <span><PanelsTopLeft :size="15"/>Screen 会话</span>
      <div class="sidebar-heading-actions">
        <button type="button" class="icon-button" title="刷新会话列表" aria-label="刷新 Screen 会话" :disabled="busy || !ready || !!terminating" @click="run(list)"><RefreshCw :size="14" :class="{ spin: busy }"/></button>
        <button type="button" class="icon-button" title="收起 Screen 面板" aria-label="收起 Screen 面板" @click="emit('close')"><X :size="15"/></button>
      </div>
    </div>
    <div v-if="session" class="side-context"><span :title="session.endpoint">{{ session.name }}</span></div>
    <p v-if="!ready" class="side-empty">{{ session?.phase === 'connecting' || session?.phase === 'authenticating' ? '正在连接服务器…' : '连接 SSH 服务器后查看 Screen 会话。' }}</p>
    <div v-else class="screen-body" :aria-busy="busy">
      <p v-if="error" class="error-box" role="alert">{{ error }}</p>
      <form class="screen-create" @submit.prevent="create">
        <input v-model="name" required maxlength="64" pattern="[a-zA-Z0-9_][a-zA-Z0-9_\-]{0,63}" autocomplete="off" aria-label="Screen 会话名称" placeholder="会话名称" :disabled="busy || !ready || !!terminating">
        <button type="submit" :disabled="busy || !ready || !!terminating">创建</button>
      </form>
      <p v-if="!sessions.length && !error" class="side-empty" role="status">{{ busy ? '正在读取 Screen 会话…' : '暂无 Screen 会话。' }}</p>
      <ul class="screen-list" aria-label="远端 Screen 会话">
        <li v-for="item in sessions" :key="item.id">
          <div><strong>{{ item.id }}</strong><small>{{ statusLabels[item.status] || item.status }}</small></div>
          <div class="screen-actions">
            <button v-if="item.status === 'detached'" type="button" :disabled="busy || !ready || !!terminating" @click="restore(item)">恢复</button>
            <button v-if="['attached', 'detached', 'multi'].includes(item.status)" type="button" class="danger" :disabled="busy || !ready || !!terminating" @click="terminating = item">终止…</button>
          </div>
        </li>
      </ul>
    </div>
    <div v-if="terminating" class="screen-confirm">
      <p role="status">终止 {{ terminating.id }} 会关闭会话中的程序。</p>
      <div class="screen-actions">
        <button type="button" :disabled="busy" @click="terminating = undefined">取消</button>
        <button type="button" class="danger-button" :disabled="busy || !ready" @click="terminate(terminating)">确认终止</button>
      </div>
    </div>
  </section>
</template>

<style scoped>
.screen-panel, .screen-body { display: flex; flex: 1; flex-direction: column; min-height: 0; }
.screen-body { padding: 8px; gap: 8px; }
.screen-create, .screen-actions { display: flex; align-items: center; gap: 6px; }
.screen-create input { flex: 1; min-width: 0; }
.screen-create button, .screen-actions button { flex: none; white-space: nowrap; }
.screen-list { list-style: none; padding: 0; margin: 0; overflow: auto; }
.screen-list li { display: flex; justify-content: space-between; gap: 8px; align-items: center; padding: 8px 4px; border-bottom: 1px solid var(--border-soft); }
.screen-list li > div:first-child { min-width: 0; }
.screen-list strong, .screen-confirm p { overflow-wrap: anywhere; }
.screen-list small { display: block; color: var(--muted); }
.screen-confirm { padding: 8px; border-top: 1px solid var(--border-soft); }
.screen-confirm p { margin: 0 0 8px; }
.screen-confirm .screen-actions { justify-content: flex-end; }
</style>
