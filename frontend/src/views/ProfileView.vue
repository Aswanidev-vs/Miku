<script setup lang="ts">
import { onMounted, onUnmounted, computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Browser } from '@wailsio/runtime'
import { useAuthStore } from '../stores'
import { useUserStore } from '../stores'
import { useAnimeStore } from '../stores/anime'
import { useSettings, type MyListCardSize } from '../composables/useSettings'
import { useUpdate } from '../composables/useUpdate'
import { clearGqlCache } from '../api/graphql'
import UserFavorites from '../components/profile/UserFavorites.vue'
import SocialList from '../components/profile/SocialList.vue'
import ActivityItem from '../components/feed/ActivityItem.vue'
import AppearanceSettings from '../components/settings/AppearanceSettings.vue'
import AniListPreferences from '../components/settings/AniListPreferences.vue'
import DiscoverCarouselSettings from '../components/settings/DiscoverCarouselSettings.vue'
import { renderMarkdown } from '../utils/markdown'
import type { User, TextActivity, ListActivity } from '../types'

const authStore = useAuthStore()
const userStore = useUserStore()
const animeStore = useAnimeStore()
const route = useRoute()
const router = useRouter()
const { settings, set, toggle } = useSettings()
const {
  currentVersion, hasUpdate, latestVersion, checked, checking, updateInfo, error: updateError,
  checkForUpdate,
} = useUpdate()

const user = computed(() => authStore.currentUser)
const isLoggedIn = computed(() => authStore.isLoggedIn)
const isSettingsRoute = computed(() => route.name === 'settings')
const loading = computed(() => authStore.loading || authStore.authFlowInProgress || userStore.loading)

const MY_LIST_CARD_SIZE_OPTIONS: { value: MyListCardSize; label: string; hint: string }[] = [
  { value: 'small', label: 'Small', hint: 'More titles' },
  { value: 'medium', label: 'Standard', hint: 'Balanced' },
  { value: 'large', label: 'Large', hint: 'More artwork' },
]

// Auto-sync toggle -> start/stop the 60s polling loop
watch(
  [() => settings.value.autoSync, isLoggedIn, user],
  ([on, loggedIn, currentUser]) => {
    if (on && loggedIn && currentUser) {
      animeStore.startSync(currentUser.id)
    } else {
      animeStore.stopSync()
    }
  },
  { immediate: true }
)

// Defer profile-only sections so account and preference controls render first.
const showStats = ref(false)
let statsTimer: ReturnType<typeof setTimeout> | null = null

const profileLoadedUserId = ref<number | null>(null)

async function loadProfileData() {
  if (isSettingsRoute.value || !isLoggedIn.value || !user.value) {
    profileLoadedUserId.value = null
    return
  }
  if (profileLoadedUserId.value === user.value.id) return

  profileLoadedUserId.value = user.value.id
  if (settings.value.showRecentActivity) {
    await loadHistoryPage(1, false)
  }
  userStore.fetchFollowing(user.value.id)
  userStore.fetchFollowers(user.value.id)
}

// Activity history lives in local state — the shared userStore.activities
// belongs to the feed and must not be overwritten by the profile view.
const HISTORY_PER_PAGE = 10
const profileActivities = ref<(TextActivity | ListActivity)[]>([])
const historyPage = ref(1)
const historyHasNextPage = ref(false)
const historyAppendLoading = ref(false)

async function loadHistoryPage(page: number, append: boolean) {
  if (!user.value || historyAppendLoading.value) return
  historyAppendLoading.value = true
  try {
    const { items, pageInfo } = await userStore.fetchUserActivityPage(user.value.id, page, HISTORY_PER_PAGE)
    if (append) {
      const seen = new Set(profileActivities.value.map((a) => a.id))
      profileActivities.value = [...profileActivities.value, ...items.filter((a) => !seen.has(a.id))]
    } else {
      profileActivities.value = items
    }
    historyPage.value = page
    historyHasNextPage.value = pageInfo?.hasNextPage ?? false
  } catch {
    // keep whatever already loaded; the section degrades gracefully
  } finally {
    historyAppendLoading.value = false
  }
}

function loadMoreHistory() {
  loadHistoryPage(historyPage.value + 1, true)
}

function openMedia(id: number) {
  router.push({ name: 'media-detail', params: { id } })
}

// Tap a user's avatar: your own goes to the in-app profile, friends open their
// AniList profile in the system browser (no per-user profile route exists yet).
function openUser(activity: TextActivity | ListActivity) {
  const u = activity.user
  if (!u?.name) return
  if (user.value && u.id === user.value.id) {
    router.push({ name: 'profile' })
  } else {
    const url = `https://anilist.co/user/${encodeURIComponent(u.name)}`
    Browser.OpenURL(url).catch(() => window.open(url, '_blank'))
  }
}

watch(
  () => settings.value.showRecentActivity,
  (enabled) => {
    if (!isSettingsRoute.value && enabled && isLoggedIn.value && user.value && profileActivities.value.length === 0) {
      loadHistoryPage(1, false)
    }
  }
)

watch([isLoggedIn, user], () => {
  loadProfileData()
}, { immediate: true })

onMounted(() => {
  // Defer profile sections by 300ms so the page heading appears immediately.
  statsTimer = setTimeout(() => { showStats.value = true }, 300)
})

onUnmounted(() => {
  if (statsTimer) clearTimeout(statsTimer)
})

async function handleLogin() {
  await authStore.login()
}

async function handleLogout() {
  animeStore.stopSync()
  animeStore.clearMyList()
  clearGqlCache()
  await authStore.logout()
}

async function handleCheckForUpdates() {
  await checkForUpdate(true)
}

// Open AniList profiles in the system browser (no per-user profile route exists yet)
function handleSocialSelect(u: User) {
  if (user.value && u.id === user.value.id) return
  const url = `https://anilist.co/user/${encodeURIComponent(u.name)}`
  openUrl(url)
}

async function openUrl(url: string) {
  const androidBridge = (window as Window & {
    wails?: { platform?: () => string; openInBrowser?: (url: string) => void }
  }).wails

  if (androidBridge?.platform?.() === 'android' && androidBridge.openInBrowser) {
    androidBridge.openInBrowser(url)
    return
  }

  try {
    await Browser.OpenURL(url)
  } catch {
    window.open(url, '_blank')
  }
}

function handleAboutClick(e: Event) {
  const target = e.target as HTMLElement
  if (target.classList.contains('description-link') || target.tagName.toLowerCase() === 'a') {
    e.preventDefault()
    const url = target.getAttribute('data-url') || target.getAttribute('href')
    if (url) {
      openUrl(url)
    }
  } else if (target.classList.contains('spoiler')) {
    target.classList.toggle('revealed')
  }
}
</script>

<template>
  <div class="profile-view">
    <header v-if="isSettingsRoute" class="settings-header safe-area-top">
      <h1 class="settings-title">Settings</h1>
      <p class="settings-sub">Account &amp; preferences for Miku</p>
    </header>

    <header v-else class="profile-header safe-area-top">
      <template v-if="user">
        <img :src="user.avatar.large" :alt="user.name" class="profile-avatar" />
        <div class="profile-header-copy">
          <p class="profile-kicker">AniList profile</p>
          <h1>{{ user.name }}</h1>
          <p class="profile-sub">Your identity, social graph, and recent activity</p>
        </div>
      </template>
      <template v-else>
        <div class="profile-header-copy">
          <p class="profile-kicker">Miku account</p>
          <h1>Your profile</h1>
          <p class="profile-sub">Connect AniList to see your profile and activity</p>
        </div>
      </template>
    </header>

    <template v-if="isSettingsRoute">
      <!-- Account and connection controls belong to Settings. -->
      <section class="account-card">
      <template v-if="isLoggedIn">
        <img v-if="user" :src="user.avatar.large" :alt="user.name" class="account-avatar" />
        <div v-else class="account-logo">
          <img src="/logo.png" alt="Miku" width="56" height="56" />
        </div>
        <div class="account-info">
          <span class="account-name">{{ user ? user.name : 'AniList connected' }}</span>
          <span class="account-status" :class="{ muted: !user }">
            <span v-if="user" class="status-dot" />
            {{ user ? 'Connected to AniList' : 'Profile temporarily unavailable' }}
          </span>
        </div>
        <button class="btn btn-secondary signout-btn" @click="handleLogout" :disabled="loading">
          Sign Out
        </button>
      </template>

      <template v-else>
        <div class="account-logo">
          <img src="/logo.png" alt="Miku" width="56" height="56" />
        </div>
        <div class="account-info">
          <span class="account-name">Not signed in</span>
          <span class="account-status muted">Connect your AniList account to track anime</span>
        </div>
        <button class="btn btn-primary signin-btn" @click="handleLogin" :disabled="loading">
          <span v-if="loading" class="spinner" />
          <span v-else>Sign in with AniList</span>
        </button>
      </template>
      </section>

      <p v-if="authStore.error" class="inline-error">{{ authStore.error }}</p>

      <!-- Manual update status and trigger -->
      <button class="update-card" type="button" @click="handleCheckForUpdates" :disabled="checking">
      <span class="update-card-icon" :class="{ checking }">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M20 11a8.1 8.1 0 0 0-14.9-4L3 9" />
          <path d="M3 4v5h5" />
          <path d="M4 13a8.1 8.1 0 0 0 14.9 4L21 15" />
          <path d="M21 20v-5h-5" />
        </svg>
      </span>
      <span class="update-card-copy">
        <span class="update-card-title">Check for Updates</span>
        <span class="update-card-status" v-if="checking">Checking for updates...</span>
        <span class="update-card-status update-available" v-else-if="hasUpdate && updateInfo">
          Update available · v{{ updateInfo.latestVersion.replace(/^v/, '') }}
        </span>
        <span class="update-card-status up-to-date" v-else-if="checked && updateInfo">
          App is up to date · v{{ updateInfo.currentVersion }}
        </span>
        <span class="update-card-status" v-else>Tap to check your installed version</span>
      </span>
      <span class="update-card-chevron">›</span>
      </button>
      <p v-if="updateError" class="inline-error update-error">{{ updateError }}</p>

      <!-- Preferences -->
      <section class="settings-group">
      <h3 class="group-title">Preferences</h3>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">Auto-sync with AniList</span>
          <span class="setting-hint">Refresh your list every 60 seconds</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.autoSync }"
          role="switch"
          :aria-checked="settings.autoSync"
          :disabled="!isLoggedIn"
          @click="toggle('autoSync')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row">
        <div class="setting-text">
          <span class="setting-label">Compact layout</span>
          <span class="setting-hint">Smaller cards &amp; denser grids</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.compact }"
          role="switch"
          :aria-checked="settings.compact"
          @click="toggle('compact')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row setting-row--choice">
        <div class="setting-text">
          <span class="setting-label">My List card size</span>
          <span class="setting-hint">Choose how much artwork each title gets</span>
        </div>
        <div class="setting-choice-group" role="radiogroup" aria-label="My List card size">
          <button
            v-for="option in MY_LIST_CARD_SIZE_OPTIONS"
            :key="option.value"
            class="setting-choice"
            :class="{ active: settings.myListCardSize === option.value }"
            role="radio"
            :aria-checked="settings.myListCardSize === option.value"
            :title="option.hint"
            type="button"
            @click="set('myListCardSize', option.value)"
          >
            {{ option.label }}
          </button>
        </div>
      </div>

      <div class="setting-row">
        <div class="setting-text">
          <span class="setting-label">Reduce motion</span>
          <span class="setting-hint">Minimize animations &amp; transitions</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.reduceMotion }"
          role="switch"
          :aria-checked="settings.reduceMotion"
          @click="toggle('reduceMotion')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">Recent activity</span>
          <span class="setting-hint">Show your recent activity feed on profile</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.showRecentActivity }"
          role="switch"
          :aria-checked="settings.showRecentActivity"
          :disabled="!isLoggedIn"
          @click="toggle('showRecentActivity')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">Top Genres</span>
          <span class="setting-hint">Show top genres in your stats breakdown</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.showTopGenres }"
          role="switch"
          :aria-checked="settings.showTopGenres"
          :disabled="!isLoggedIn"
          @click="toggle('showTopGenres')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">Top Tags</span>
          <span class="setting-hint">Show top tags in your stats breakdown</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.showTopTags }"
          role="switch"
          :aria-checked="settings.showTopTags"
          :disabled="!isLoggedIn"
          @click="toggle('showTopTags')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">Top Studios</span>
          <span class="setting-hint">Show top studios in your stats breakdown</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.showTopStudios }"
          role="switch"
          :aria-checked="settings.showTopStudios"
          :disabled="!isLoggedIn"
          @click="toggle('showTopStudios')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">Top Staff</span>
          <span class="setting-hint">Show top staff in your stats breakdown</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.showTopStaff }"
          role="switch"
          :aria-checked="settings.showTopStaff"
          :disabled="!isLoggedIn"
          @click="toggle('showTopStaff')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">Top Voice Actors</span>
          <span class="setting-hint">Show top voice actors in your stats breakdown</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.showTopVoiceActors }"
          role="switch"
          :aria-checked="settings.showTopVoiceActors"
          :disabled="!isLoggedIn"
          @click="toggle('showTopVoiceActors')"
        >
          <span class="switch-knob" />
        </button>
      </div>

      <div class="setting-row" :class="{ disabled: !isLoggedIn }">
        <div class="setting-text">
          <span class="setting-label">About Me</span>
          <span class="setting-hint">Show your About Me bio on profile</span>
        </div>
        <button
          class="switch"
          :class="{ on: settings.showAbout }"
          role="switch"
          :aria-checked="settings.showAbout"
          :disabled="!isLoggedIn"
          @click="toggle('showAbout')"
        >
          <span class="switch-knob" />
        </button>
      </div>
      </section>

      <!-- Appearance + AniList prefs: side-by-side on desktop, stacked on mobile -->
      <div class="settings-columns">
        <AppearanceSettings />
        <AniListPreferences />
      </div>

      <DiscoverCarouselSettings />

      <section class="settings-group">
        <h3 class="group-title">About Miku</h3>
        <div class="about-row">
          <span class="about-label">App</span>
          <span class="about-value">Miku · AniList Client</span>
        </div>
        <div class="about-row">
          <span class="about-label">Version</span>
          <span class="about-value">
            v{{ currentVersion }}
            <span v-if="hasUpdate" class="update-indicator">
              → v{{ latestVersion.replace(/^v/, '') }} available
            </span>
          </span>
        </div>
        <div class="about-row">
          <span class="about-label">Data</span>
          <span class="about-value">Provided by AniList</span>
        </div>
      </section>
    </template>

    <template v-else-if="isLoggedIn && user && showStats">
      <section v-if="settings.showAbout && user.about" class="settings-group">
        <h3 class="group-title">About Me</h3>
        <div class="about-me" v-html="renderMarkdown(user.about)" @click="handleAboutClick"></div>
      </section>
      <section class="settings-group">
        <h3 class="group-title">Social</h3>
        <SocialList title="Following" :users="userStore.followingUsers" @select="handleSocialSelect" />
        <SocialList title="Followers" :users="userStore.followerUsers" @select="handleSocialSelect" />
      </section>
      <section v-if="user.favourites" class="settings-group">
        <h3 class="group-title">Favorites</h3>
        <UserFavorites v-if="user.favourites" :favorites="user.favourites" />
      </section>
      <!-- Recent Activity (when enabled in preferences) -->
      <section v-if="settings.showRecentActivity" class="settings-group">
        <h3 class="group-title">Recent Activity</h3>
        <div v-if="profileActivities.length" class="activity-history">
          <ActivityItem
            v-for="a in profileActivities"
            :key="a.id"
            :activity="a"
            @open-media="openMedia"
            @open-user="openUser"
          />
          <button
            v-if="historyHasNextPage && !historyAppendLoading"
            class="btn btn-secondary load-more"
            :disabled="historyAppendLoading"
            @click="loadMoreHistory"
          >
            Load more
          </button>
          <p v-if="historyAppendLoading" class="loading-more-hint">Loading…</p>
        </div>
        <p v-else class="history-empty">No activity yet</p>
      </section>
    </template>

    <div v-else-if="!isLoggedIn" class="profile-empty">
      <p>Sign in with AniList to see your profile.</p>
      <button class="btn btn-primary" type="button" @click="handleLogin">Sign in with AniList</button>
    </div>
  </div>
</template>

<style scoped>
.profile-view {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 100%;
  background: var(--bg-deepest);
  padding-bottom: var(--space-xl);
  max-width: none;
  margin: 0;
  width: 100%;
}

.settings-header {
  padding: var(--space-3xl) var(--space-lg) var(--space-lg);
}

.settings-title {
  font-family: var(--font-heading);
  font-size: var(--font-size-2xl);
  font-weight: var(--font-weight-semibold);
  color: var(--text-primary);
  letter-spacing: var(--letter-spacing-tight);
  line-height: 1.05;
}

.settings-sub {
  margin-top: var(--space-xs);
  font-size: var(--font-size-sm);
  color: var(--text-muted);
}

.profile-header {
  display: flex;
  align-items: center;
  gap: var(--space-lg);
  padding: var(--space-3xl) var(--space-lg) var(--space-lg);
}

.profile-avatar {
  width: 76px;
  height: 76px;
  flex-shrink: 0;
  border: 2px solid var(--color-primary);
  border-radius: 50%;
  object-fit: cover;
}

.profile-header-copy {
  min-width: 0;
}

.profile-kicker {
  margin-bottom: var(--space-xs);
  color: var(--color-primary);
  font-size: var(--font-size-xs);
  font-weight: var(--font-weight-semibold);
}

.profile-header h1 {
  font-family: var(--font-heading);
  font-size: var(--font-size-2xl);
  font-weight: var(--font-weight-semibold);
  line-height: 1.05;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.profile-sub {
  margin-top: var(--space-xs);
  color: var(--text-muted);
  font-size: var(--font-size-sm);
}

.profile-empty {
  display: grid;
  min-height: 50vh;
  place-content: center;
  justify-items: center;
  gap: var(--space-md);
  padding: var(--space-xl);
  color: var(--text-muted);
  font-size: var(--font-size-sm);
  text-align: center;
}

/* Account */
.account-card {
  display: flex;
  align-items: center;
  gap: var(--space-md);
  margin: 0 var(--space-lg) var(--space-md);
  padding: var(--space-md);
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-lg);
}

.account-avatar {
  width: 52px;
  height: 52px;
  border-radius: var(--radius-full);
  object-fit: cover;
  border: 2px solid var(--color-primary);
  flex-shrink: 0;
}

.account-logo {
  width: 52px;
  height: 52px;
  border-radius: var(--radius-lg);
  overflow: hidden;
  flex-shrink: 0;
}

.account-logo img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.account-info {
  display: flex;
  flex-direction: column;
  min-width: 0;
  flex: 1;
}

.account-name {
  font-family: var(--font-body);
  font-size: var(--font-size-md);
  font-weight: var(--font-weight-bold);
  color: var(--text-primary);
}

.account-status {
  display: flex;
  align-items: center;
  gap: var(--space-xs);
  font-size: var(--font-size-xs);
  color: var(--status-watching);
  margin-top: 2px;
}

.account-status.muted {
  color: var(--text-muted);
}

.status-dot {
  width: 7px;
  height: 7px;
  border-radius: var(--radius-full);
  background: var(--status-watching);
  box-shadow: 0 0 8px var(--status-watching);
}

.signin-btn,
.signout-btn {
  flex-shrink: 0;
  min-height: 42px;
}

.inline-error {
  margin: 0 var(--space-lg) var(--space-md);
  font-size: var(--font-size-xs);
  color: var(--status-dropped);
}

.update-card {
  display: flex;
  align-items: center;
  gap: var(--space-md);
  width: calc(100% - (var(--space-lg) * 2));
  margin: 0 var(--space-lg) var(--space-md);
  padding: var(--space-md);
  text-align: left;
  color: inherit;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-lg);
  cursor: pointer;
  transition: border-color var(--transition-fast), background var(--transition-fast), transform var(--transition-fast);
}

.update-card:hover:not(:disabled) {
  background: var(--bg-elevated);
  border-color: var(--color-primary);
}

.update-card:active:not(:disabled) { transform: scale(0.99); }
.update-card:disabled { cursor: wait; opacity: 0.8; }

.update-card-icon {
  display: grid;
  place-items: center;
  width: 38px;
  height: 38px;
  flex-shrink: 0;
  color: var(--color-primary);
  background: var(--color-primary-subtle);
  border-radius: var(--radius-md);
}

.update-card-icon svg { width: 20px; height: 20px; }
.update-card-icon.checking svg { animation: spin 0.9s linear infinite; }
.update-card-copy { display: flex; flex-direction: column; min-width: 0; flex: 1; }
.update-card-title { color: var(--text-primary); font-size: var(--font-size-sm); font-weight: var(--font-weight-semibold); }
.update-card-status { margin-top: 3px; color: var(--text-muted); font-size: var(--font-size-xs); overflow-wrap: anywhere; }
.update-card-status.update-available { color: var(--color-primary); }
.update-card-status.up-to-date { color: var(--status-watching); }
.update-card-chevron { color: var(--text-muted); font-size: 26px; line-height: 1; }

/* Settings groups */
.settings-group {
  margin: var(--space-lg) var(--space-lg) 0;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-lg);
  padding: var(--space-md) var(--space-md) var(--space-lg);
}

.group-title {
  font-family: var(--font-heading);
  font-size: var(--font-size-md);
  font-weight: var(--font-weight-semibold);
  color: var(--text-primary);
  margin-bottom: var(--space-md);
  padding-left: var(--space-xs);
}

.about-me {
  font-size: var(--font-size-sm);
  color: var(--text-secondary);
  line-height: var(--line-height-relaxed, 1.7);
  overflow-wrap: anywhere;
  word-break: break-word;
  overflow-x: auto;
}

.about-me :deep(*) {
  max-width: 100%;
  box-sizing: border-box;
}

.about-me :deep(center) {
  text-align: center;
  display: block;
}

.about-me :deep(img) {
  max-width: 100%;
  height: auto;
  border-radius: var(--radius-md);
  margin: 3px 4px;
  display: inline-block;
  vertical-align: middle;
  object-fit: contain;
}

.about-me :deep(a) {
  color: var(--color-primary);
  text-decoration: underline;
  text-underline-offset: 2px;
  word-break: break-word;
}

.about-me :deep(blockquote) {
  border-left: 3px solid var(--color-primary);
  padding-left: var(--space-md);
  margin: var(--space-sm) 0;
  color: var(--text-muted);
  font-style: italic;
}

.about-me :deep(pre) {
  background: var(--bg-deep);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-md);
  padding: var(--space-sm);
  overflow-x: auto;
  font-family: var(--font-mono);
  font-size: var(--font-size-xs);
  white-space: pre-wrap;
  word-break: break-all;
}

.about-me :deep(code) {
  font-family: var(--font-mono);
  background: var(--bg-deep);
  padding: 2px 4px;
  border-radius: 4px;
  font-size: 0.9em;
  word-break: break-word;
}

.about-me :deep(hr) {
  border: none;
  border-top: 1px solid var(--border-subtle);
  margin: var(--space-md) 0;
}

.about-me :deep(table) {
  width: auto;
  max-width: 100%;
  border-collapse: collapse;
  margin: var(--space-sm) auto;
  display: block;
  overflow-x: auto;
  -webkit-overflow-scrolling: touch;
}

.about-me :deep(th),
.about-me :deep(td) {
  padding: var(--space-xs) var(--space-sm);
  border: 1px solid var(--border-subtle);
}

.about-me :deep(iframe),
.about-me :deep(video) {
  max-width: 100%;
  border-radius: var(--radius-md);
}

.about-me :deep(h1) { font-size: var(--font-size-xl); margin: var(--space-md) 0 var(--space-xs); line-height: 1.2; }
.about-me :deep(h2) { font-size: var(--font-size-lg); margin: var(--space-md) 0 var(--space-xs); line-height: 1.25; }
.about-me :deep(h3) { font-size: var(--font-size-md); margin: var(--space-sm) 0 var(--space-xs); line-height: 1.3; }
.about-me :deep(h4),
.about-me :deep(h5),
.about-me :deep(h6) { font-size: var(--font-size-sm); margin: var(--space-xs) 0; }

.about-me :deep(.spoiler) {
  background: var(--bg-elevated);
  color: transparent;
  border-radius: var(--radius-xs);
  padding: 0 4px;
  cursor: pointer;
  user-select: none;
  transition: color var(--transition-fast), background var(--transition-fast);
  display: inline;
}

.about-me :deep(.spoiler:hover),
.about-me :deep(.spoiler.revealed) {
  color: var(--text-primary);
  background: var(--bg-hover);
}

/* Recent Activity */
.activity-history {
  padding: 0 var(--space-xs);
}

.load-more {
  width: 100%;
  margin-top: var(--space-md);
}

.loading-more-hint {
  margin-top: var(--space-sm);
  font-size: var(--font-size-xs);
  color: var(--text-muted);
  text-align: center;
}

.history-empty {
  font-size: var(--font-size-sm);
  color: var(--text-muted);
}

.setting-row {
  display: flex;
  align-items: center;
  gap: var(--space-md);
  padding: var(--space-sm) var(--space-xs);
  border-radius: var(--radius-md);
  transition: background var(--transition-fast), opacity var(--transition-fast);
}

.setting-row + .setting-row {
  border-top: 1px solid var(--border-subtle);
}

.setting-row.disabled {
  opacity: 0.45;
}

.setting-text {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-width: 0;
}

.setting-label {
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
  color: var(--text-primary);
}

.setting-hint {
  font-size: var(--font-size-xs);
  color: var(--text-muted);
  margin-top: 1px;
}

.setting-row--choice {
  align-items: flex-start;
}

.setting-choice-group {
  display: flex;
  flex-shrink: 0;
  flex-wrap: wrap;
  gap: 3px;
  padding: 3px;
  background: var(--bg-deep);
  border: 1px solid var(--border-default);
  border-radius: var(--radius-full);
}

.setting-choice {
  min-width: 68px;
  padding: 6px 9px;
  color: var(--text-muted);
  border-radius: var(--radius-full);
  font-size: var(--font-size-xs);
  font-weight: var(--font-weight-semibold);
  white-space: nowrap;
  transition: color var(--transition-fast), background var(--transition-fast), box-shadow var(--transition-fast);
}

.setting-choice:hover:not(.active) {
  color: var(--text-primary);
  background: var(--bg-hover);
}

.setting-choice.active {
  color: var(--text-on-primary);
  background: var(--color-primary);
  box-shadow: 0 0 0 2px var(--color-primary-glow);
}

/* Switch */
.switch {
  position: relative;
  width: 46px;
  height: 28px;
  flex-shrink: 0;
  border-radius: var(--radius-full);
  background: var(--bg-hover);
  border: 1px solid var(--border-default);
  cursor: pointer;
  transition: background var(--transition-fast), border-color var(--transition-fast);
}

.switch:disabled {
  cursor: not-allowed;
}

.switch.on {
  background: var(--color-primary);
  border-color: transparent;
}

.switch-knob {
  position: absolute;
  top: 2px;
  left: 2px;
  width: 22px;
  height: 22px;
  border-radius: var(--radius-full);
  background: #fff;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.3);
  transition: transform var(--transition-fast);
}

.switch.on .switch-knob {
  transform: translateX(18px);
}

/* About */
.about-row {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: var(--space-sm) var(--space-xs);
}

.about-row + .about-row {
  border-top: 1px solid var(--border-subtle);
}

.about-label {
  font-size: var(--font-size-sm);
  color: var(--text-muted);
}

.about-value {
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
  color: var(--text-primary);
  display: flex;
  align-items: center;
  gap: var(--space-xs);
}

.update-indicator {
  color: var(--color-primary);
  font-size: var(--font-size-xs);
  font-weight: var(--font-weight-medium);
}

/* Desktop: use the shared full-width page canvas. The settings groups keep
   their own borders and internal padding so the wider layout stays composed. */
@media (min-width: 1024px) {
  .profile-view {
    max-width: none;
    margin: 0;
  }

  .settings-group {
    margin-inline: 0;
  }

  .account-card {
    max-width: 100%;
  }
}
/* Settings columns: stacked on mobile, side-by-side on desktop */
.settings-columns {
  display: flex;
  flex-direction: column;
  gap: var(--space-lg);
}

@media (min-width: 1024px) {
  .settings-columns {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: var(--space-xl);
    align-items: start;
  }
}

@media (max-width: 820px) {
  .settings-header,
  .profile-header {
    padding-top: var(--space-lg);
    padding-right: 0;
    padding-left: 0;
  }

  .settings-title {
    display: none;
  }

  .settings-sub {
    margin-top: 0;
  }

  .account-card,
  .settings-group {
    margin-right: 0;
    margin-left: 0;
  }

  .update-card {
    width: 100%;
    margin-right: 0;
    margin-left: 0;
  }

  .inline-error {
    margin-right: 0;
    margin-left: 0;
  }
}

@media (max-width: 640px) {
  .profile-header {
    align-items: flex-start;
    gap: var(--space-md);
  }

  .profile-header h1 {
    font-size: clamp(24px, 7vw, var(--font-size-2xl));
  }

  .profile-sub {
    max-width: 30ch;
  }
}

/* Spinner */
.spinner {
  width: 18px;
  height: 18px;
  border: 2px solid rgba(255, 255, 255, 0.4);
  border-top-color: #fff;
  border-radius: 50%;
  animation: spin 0.7s linear infinite;
}

@keyframes spin {
  to { transform: rotate(360deg); }
}

@media (max-width: 540px) {
  .setting-row--choice {
    flex-direction: column;
    align-items: stretch;
    gap: var(--space-sm);
  }

  .setting-choice-group {
    justify-content: stretch;
  }

  .setting-choice {
    flex: 1;
  }
}

/* Small Android screens: stack the action below the account details so the
   account name/status never gets squeezed into an unreadable column. */
@media (max-width: 420px) {
  .settings-header {
    padding-right: 0;
    padding-left: 0;
  }

  .profile-header {
    align-items: flex-start;
    padding-right: 0;
    padding-left: 0;
  }

  .profile-avatar {
    width: 56px;
    height: 56px;
  }

  .account-card {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--space-sm) var(--space-md);
    margin-right: 0;
    margin-left: 0;
    padding: var(--space-sm);
  }

  .account-avatar,
  .account-logo {
    width: 44px;
    height: 44px;
  }

  .account-info {
    align-self: center;
  }

  .account-name,
  .account-status {
    overflow-wrap: anywhere;
  }

  .signin-btn,
  .signout-btn {
    grid-column: 1 / -1;
    width: 100%;
  }

  .inline-error {
    margin-right: 0;
    margin-left: 0;
  }

  .update-card {
    width: 100%;
    margin-right: 0;
    margin-left: 0;
  }

  .settings-group {
    margin-right: 0;
    margin-left: 0;
    padding-right: var(--space-sm);
    padding-left: var(--space-sm);
  }

  .setting-row {
    gap: var(--space-sm);
  }

  .about-row {
    align-items: flex-start;
    gap: var(--space-sm);
  }

  .about-value {
    min-width: 0;
    text-align: right;
    overflow-wrap: anywhere;
  }
}
</style>
