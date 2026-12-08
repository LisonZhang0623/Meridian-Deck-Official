import { computed, ref, watch, type Ref } from 'vue'
import { notify, type Workspace } from './workbench'

export function useFolderBookmarks(session: Readonly<Ref<Workspace | undefined>>) {
  const key = computed(() => session.value && 'meridian.folder-bookmarks.' + JSON.stringify([session.value.profileId, session.value.connectionKey]))
  const bookmarks = ref<string[]>([])
  watch(key, value => {
    bookmarks.value = []
    if (!value) return
    try {
      const saved: unknown = JSON.parse(localStorage.getItem(value) || '[]')
      if (Array.isArray(saved)) bookmarks.value = saved.filter((item): item is string =>
        typeof item === 'string' && item.startsWith('/') && item.length <= 4096 && !/[\x00\r\n]/.test(item)).slice(0, 100)
    } catch { /* Start with an empty bookmark list. */ }
  }, { immediate: true, flush: 'sync' })

  function toggleBookmark(path: string): void {
    if (!key.value || !path.startsWith('/')) return
    const saved = bookmarks.value
    if (!saved.includes(path) && saved.length >= 100) {
      notify('每台服务器最多保存 100 个文件夹书签')
      return
    }
    const updated = saved.includes(path) ? saved.filter(item => item !== path) : [...saved, path]
    try { localStorage.setItem(key.value, JSON.stringify(updated)) }
    catch { notify('无法保存文件夹书签') }
    bookmarks.value = updated
  }

  return { bookmarks, toggleBookmark }
}
