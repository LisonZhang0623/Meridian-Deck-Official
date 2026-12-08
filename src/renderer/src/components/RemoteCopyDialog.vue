<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { X } from '@lucide/vue'
import { state, unwrap, workspaceRequest, type Workspace } from '../workbench'

const props = defineProps<{ session: Workspace; paths: string[] }>()
const emit = defineEmits<{ close: [] }>()
const modal = ref<HTMLDialogElement>()
const selected = ref(''), directory = ref(''), error = ref('')
const busy = ref(false)
const source = workspaceRequest(props.session)
const targets = computed(() => state.sessions.filter(session => session.id !== source.id &&
  session.connectionKey !== props.session.connectionKey && session.phase === 'connected' && !session.sftpError))
const target = computed(() => targets.value.find(session => session.id === selected.value))
const current = computed(() => source.current() && props.session.phase === 'connected' && !props.session.sftpError)
onMounted(() => {
  selected.value = targets.value[0]?.id ?? ''
  chooseDirectory()
  modal.value?.showModal()
})
function chooseDirectory(): void {
  directory.value = target.value?.directory || target.value?.home || ''
}
function close(): void { if (!busy.value) emit('close') }
async function submit(): Promise<void> {
  const recipient = target.value, copyRemote = window.sshTool.copyRemote
  if (!current.value || !recipient || !copyRemote || busy.value) return
  busy.value = true
  error.value = ''
  try {
    unwrap(await copyRemote(source.id, recipient.id, props.paths, directory.value))
    state.transferOpen = true
    emit('close')
  } catch (cause) {
    error.value = (cause as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <dialog ref="modal" class="name-dialog" @cancel.prevent="close">
    <form @submit.prevent="submit">
      <header class="dialog-header">
        <h2>传输到服务器</h2>
        <button type="button" class="icon-button" aria-label="关闭" :disabled="busy" @click="close"><X :size="17"/></button>
      </header>
      <div class="dialog-body">
        <p>{{ session.name }} · {{ paths.length }} 项</p>
        <p v-if="!current" class="error-box">源服务器连接已断开。</p>
        <p v-else-if="!targets.length">请先连接目标服务器并确认远程文件可用。</p>
        <template v-else>
          <label>目标会话<select v-model="selected" required :disabled="busy" @change="chooseDirectory">
            <option v-for="item in targets" :key="item.id" :value="item.id">{{ item.name }} · {{ item.endpoint }}</option>
          </select></label>
          <label>目标目录<input v-model="directory" required :disabled="busy" placeholder="/path/to/directory" autocomplete="off"></label>
          <small class="muted">优先尝试服务器直传，无法建立直连时使用本机转发。同名文件会保留。</small>
        </template>
        <p v-if="error" class="error-box" role="alert">{{ error }}</p>
      </div>
      <footer class="dialog-footer">
        <button type="button" :disabled="busy" @click="close">取消</button>
        <button type="submit" class="primary" :disabled="busy || !current || !target || !directory.startsWith('/')">开始传输</button>
      </footer>
    </form>
  </dialog>
</template>
