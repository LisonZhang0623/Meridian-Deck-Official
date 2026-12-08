<script setup lang="ts">
import { ref, watch } from 'vue'

const props = defineProps<{ src: string; active: boolean }>()
const player = ref<HTMLVideoElement>()
const ready = ref(false)
const error = ref('')
function checkDuration(): void {
  const video = player.value
  if (!video || video.readyState === 0) return
  if (!Number.isFinite(video.duration) || video.duration <= 0 || video.duration > 60) {
    video.pause()
    error.value = '只能预览 1 分钟以内的 MP4，请下载后播放。'
  } else ready.value = true
}
watch(() => props.active, active => { if (!active) player.value?.pause() })
</script>

<template>
  <div class="video-preview">
    <p v-if="error" class="danger" role="alert">{{ error }}</p>
    <video v-else ref="player" aria-label="MP4 视频预览" :src="src" :controls="ready" preload="metadata" playsinline
      @loadedmetadata="checkDuration" @durationchange="checkDuration"
      @error="error = '无法播放这段 MP4，请下载后检查文件或编码。'"></video>
  </div>
</template>

<style scoped>
.video-preview { flex: 1; display: grid; place-items: center; min-height: 0; min-width: 0; padding: 12px; overflow: hidden; }
.video-preview video { max-width: 100%; max-height: 100%; min-width: 0; min-height: 0; }
</style>
