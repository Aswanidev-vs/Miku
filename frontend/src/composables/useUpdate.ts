import { ref, computed } from 'vue'

let UpdateService: any = null
let loaded = false

async function ensureLoaded() {
  if (loaded) return
  try {
    UpdateService = await import(
      '../../bindings/github.com/Aswanidev-vs/Miku/backend/update/updateservice'
    )
  } catch (e) {
    console.warn('[Miku] Update service bindings not available:', e)
  }
  loaded = true
}

export interface UpdateInfo {
  available: boolean
  currentVersion: string
  latestVersion: string
  downloadUrl: string
  assetName: string
  assetSize: number
  releaseName: string
  sha256?: string
}

const checking = ref(false)
const checked = ref(false)
const downloading = ref(false)
const downloadProgress = ref(0)
const downloadTotal = ref(0)
const downloaded = ref(0)
const downloadSpeed = ref(0)
const updateInfo = ref<UpdateInfo | null>(null)
const currentVersionFromBackend = ref<string>('')
const error = ref<string | null>(null)
const downloadedUpdatePath = ref<string | null>(null)
const installing = ref(false)

function formatUpdateError(value: unknown): string {
  const message = value instanceof Error ? value.message : String(value ?? '')
  if (/rate.?limit|429|retry in/i.test(message)) return message
  if (/network error|no such host|timed? ?out|connection refused|failed to fetch/i.test(message)) {
    return 'GitHub update service is temporarily unavailable. Check your connection and try again later.'
  }
  return message || 'Failed to check for update'
}

export function useUpdate() {
  const hasUpdate = computed(() => updateInfo.value?.available ?? false)
  const currentVersion = computed(() => updateInfo.value?.currentVersion || currentVersionFromBackend.value || '')
  const latestVersion = computed(() => updateInfo.value?.latestVersion ?? '')

  async function fetchCurrentVersion(): Promise<string> {
    await ensureLoaded()
    if (!UpdateService) return ''
    try {
      const ver = await UpdateService.GetCurrentVersion() as string
      currentVersionFromBackend.value = ver
      return ver
    } catch (e) {
      console.warn('[Miku] Failed to get current version:', e)
      return ''
    }
  }

  async function checkForUpdate(force = false): Promise<UpdateInfo | null> {
    await ensureLoaded()
    if (!UpdateService) return null

    checking.value = true
    checked.value = false
    error.value = null
    try {
      // Fetch current version first (always works, even offline)
      await fetchCurrentVersion()
      // Then check for updates (requires network)
      const check = force ? UpdateService.ForceCheckForUpdate : UpdateService.CheckForUpdate
      const info = (await check()) as UpdateInfo
      updateInfo.value = info
      checked.value = true
      return info
    } catch (e) {
      // Keep the failure available to the Settings view, but do not throw it
      // into the app's main navigation or notification flow.
      error.value = formatUpdateError(e)
      checked.value = true
      return null
    } finally {
      checking.value = false
    }
  }

  async function downloadUpdate(): Promise<string | null> {
    const info = updateInfo.value
    if (!info?.available || !info.downloadUrl) return null
    if (downloading.value) return downloadedUpdatePath.value

    await ensureLoaded()
    if (!UpdateService) return null

    downloading.value = true
    downloadProgress.value = 0
    downloaded.value = 0
    downloadTotal.value = 0
    downloadSpeed.value = 0
    downloadedUpdatePath.value = null
    error.value = null

    let lastBytes = 0
    let lastTime = Date.now()

    // Start polling for progress
    const progressInterval = setInterval(async () => {
      try {
        const progress = await UpdateService.GetDownloadProgress()
        if (progress) {
          const [dl, total, active] = progress
          const now = Date.now()
          const elapsed = (now - lastTime) / 1000

          if (elapsed > 0.1 && dl > lastBytes) {
            downloadSpeed.value = (dl - lastBytes) / elapsed
            lastBytes = dl
            lastTime = now
          }

          downloaded.value = dl
          downloadTotal.value = total
          downloadProgress.value = total > 0 ? Math.round((dl / total) * 100) : 0

          if (!active && dl > 0) {
            clearInterval(progressInterval)
          }
        }
      } catch {
        // Ignore polling errors
      }
    }, 200)

    try {
      const path = await UpdateService.DownloadUpdate(info.downloadUrl)
      clearInterval(progressInterval)
      downloadedUpdatePath.value = path
      downloadProgress.value = 100
      downloadSpeed.value = 0
      return path
    } catch (e) {
      clearInterval(progressInterval)
      error.value = e instanceof Error ? e.message : 'Download failed'
      downloadSpeed.value = 0
      return null
    } finally {
      downloading.value = false
    }
  }

  async function installUpdate(): Promise<void> {
    if (!downloadedUpdatePath.value) return
    installing.value = true
    error.value = null

    try {
      // Android must use a FileProvider URI. The Go process cannot reliably
      // launch `am` from the app's PATH, and file:// URIs are blocked on modern
      // Android versions.
      const androidBridge = (window as any).wails as {
        platform?: () => string
        installApk?: (path: string) => boolean
      } | undefined
      if (androidBridge?.platform?.() === 'android' && androidBridge.installApk) {
        const opened = androidBridge.installApk(downloadedUpdatePath.value)
        if (!opened) {
          error.value = 'Android installer could not be opened. Please try installing the downloaded APK manually.'
        }
        return
      }

      await ensureLoaded()
      if (!UpdateService) {
        error.value = 'Update installer is unavailable. Please install the downloaded APK manually.'
        return
      }

      await UpdateService.InstallUpdate(downloadedUpdatePath.value)
    } catch (e) {
      error.value = e instanceof Error ? e.message : 'Install failed'
    } finally {
      installing.value = false
    }
  }

  function dismissUpdate() {
    if (latestVersion.value) {
      localStorage.setItem('miku-dismissed-update', latestVersion.value)
    }
    updateInfo.value = null
  }

  function wasDismissedForCurrent(): boolean {
    const dismissed = localStorage.getItem('miku-dismissed-update')
    return dismissed === updateInfo.value?.latestVersion
  }

  async function cleanupOldApks(): Promise<void> {
    await ensureLoaded()
    if (!UpdateService) return
    try {
      await UpdateService.CleanupDownloads()
    } catch (e) {
      console.warn('[Miku] Failed to cleanup old APKs:', e)
    }
  }

  return {
    checking,
    checked,
    downloading,
    downloadProgress,
    downloadTotal,
    downloaded,
    downloadSpeed,
    updateInfo,
    error,
    downloadedUpdatePath,
    installing,
    hasUpdate,
    currentVersion,
    latestVersion,
    checkForUpdate,
    fetchCurrentVersion,
    downloadUpdate,
    installUpdate,
    dismissUpdate,
    wasDismissedForCurrent,
    cleanupOldApks,
  }
}
