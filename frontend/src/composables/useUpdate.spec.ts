import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('../../bindings/github.com/Aswanidev-vs/Miku/backend/update/updateservice', () => ({
  CheckForUpdate: vi.fn(),
  ForceCheckForUpdate: vi.fn(),
  GetCurrentVersion: vi.fn(),
}))

import * as UpdateService from '../../bindings/github.com/Aswanidev-vs/Miku/backend/update/updateservice'
import { useUpdate } from './useUpdate'

const updateInfo = {
  available: false,
  currentVersion: '0.13.7',
  latestVersion: 'v0.13.7',
  downloadUrl: '',
  assetName: '',
  assetSize: 0,
  releaseName: '',
  sha256: '',
}

describe('useUpdate refresh modes', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(UpdateService.GetCurrentVersion).mockResolvedValue('0.13.7')
    vi.mocked(UpdateService.CheckForUpdate).mockResolvedValue(updateInfo)
    vi.mocked(UpdateService.ForceCheckForUpdate).mockResolvedValue(updateInfo)
  })

  it('uses the normal cached check for background calls', async () => {
    const { checkForUpdate } = useUpdate()

    await checkForUpdate()

    expect(UpdateService.CheckForUpdate).toHaveBeenCalledOnce()
    expect(UpdateService.ForceCheckForUpdate).not.toHaveBeenCalled()
  })

  it('uses the forced check for an explicit user action', async () => {
    const { checkForUpdate } = useUpdate()

    await checkForUpdate(true)

    expect(UpdateService.ForceCheckForUpdate).toHaveBeenCalledOnce()
    expect(UpdateService.CheckForUpdate).not.toHaveBeenCalled()
  })

  it('shows a backend cooldown error without retrying through another path', async () => {
    const state = useUpdate()
    vi.mocked(UpdateService.ForceCheckForUpdate)
      .mockRejectedValueOnce(new Error('please wait 25s before checking for updates again'))

    await state.checkForUpdate(true)

    expect(state.error.value).toContain('please wait 25s')
    expect(UpdateService.CheckForUpdate).not.toHaveBeenCalled()
  })

  it('preserves a backend rate-limit error without falling back to the cached path', async () => {
    const state = useUpdate()
    vi.mocked(UpdateService.ForceCheckForUpdate)
      .mockRejectedValueOnce(new Error('GitHub update checks are rate limited; retry in 2m'))

    await state.checkForUpdate(true)

    expect(state.error.value).toContain('rate limited')
    expect(UpdateService.CheckForUpdate).not.toHaveBeenCalled()
  })
})
