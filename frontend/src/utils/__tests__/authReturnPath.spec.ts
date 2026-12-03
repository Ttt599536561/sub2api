import { expect, it } from 'vitest'
import { safeAuthReturnPath } from '../authReturnPath'

it('rejects external and protocol-relative login destinations', () => {
  expect(safeAuthReturnPath('https://evil.test')).toBe('/dashboard')
  expect(safeAuthReturnPath('//evil.test')).toBe('/dashboard')
  expect(safeAuthReturnPath('/\\evil.test')).toBe('/dashboard')
  expect(safeAuthReturnPath('/keys?page=2')).toBe('/keys?page=2')
})
