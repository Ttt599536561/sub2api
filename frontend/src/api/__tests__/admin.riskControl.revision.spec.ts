import { beforeEach, describe, expect, it, vi } from 'vitest'
import { updateConfig } from '../admin/riskControl'

const client = vi.hoisted(() => ({ put: vi.fn() }))
vi.mock('../client', () => ({ apiClient: client }))

describe('moderation configuration writes', () => {
  beforeEach(() => { client.put.mockReset() })

  it.each([404, 409])('keeps a conditional write conditional on HTTP %i', async (status) => {
    const error = { status }
    client.put.mockRejectedValue(error)
    await expect(updateConfig({ sample_rate: 50 }, '1.123456')).rejects.toBe(error)
    expect(client.put).toHaveBeenCalledTimes(1)
    expect(client.put).toHaveBeenCalledWith('/admin/risk-control/config/revisions/1.123456', { sample_rate: 50 })
  })

  it('uses the legacy route for a legacy configuration', async () => {
    client.put.mockResolvedValue({ data: {} })
    await updateConfig({ sample_rate: 50 })
    expect(client.put).toHaveBeenCalledTimes(1)
    expect(client.put).toHaveBeenCalledWith('/admin/risk-control/config', { sample_rate: 50 })
  })
})
