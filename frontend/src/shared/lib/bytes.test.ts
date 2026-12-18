import { describe, expect, it } from 'vitest'
import { formatBytes, formatDuration } from './bytes'

describe('formatBytes', () => {
  it('uses size units instead of compact number notation', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(999)).toBe('999 B')
    expect(formatBytes(980_300_000)).toMatch(/^980[.,]3 MB$/)
    expect(formatBytes(1_234_000_000)).toMatch(/^1[.,]2 GB$/)
    expect(formatBytes(null)).toBe('—')
  })
})

describe('formatDuration', () => {
  it('renders seconds and minutes', () => {
    expect(formatDuration(4_400)).toBe('4s')
    expect(formatDuration(125_000)).toBe('2m 5s')
    expect(formatDuration(undefined)).toBe('—')
  })
})
