# Miku project memory

## Discovered durable knowledge

- The mobile shell is controlled by `MobileHeader.vue` and `BottomNav.vue`: Settings routes to `settings`, while the header account control routes to `profile`.
- The Statistics heatmap keeps its readable cell grid on narrow screens but its outer card fills the available desktop content width.
- AniList `mediaListEntry.updatedAt` values are Unix seconds; convert them to milliseconds before comparing with browser timestamps, and invalidate superseded search requests during debounce windows.
- AniList outages must not be rendered as sign-outs: local token authentication and remote Viewer/profile availability are separate states.
- Android auth tokens belong in Wails `application.Mobile.StoragePath()` and should be atomically replaced so process kills cannot corrupt the persisted session.
- GitHub release checks persist the last result and ETag, make conditional requests during normal checks, refresh on launch/resume/manual refresh, and persist rate-limit reset state so 403/429 responses do not trigger retry loops.
- GraphQL read caches are account-scoped, request-deduplicated, mutation-invalidated, TTL-aware, and bounded by LRU eviction; private GraphQL data stays in memory.
