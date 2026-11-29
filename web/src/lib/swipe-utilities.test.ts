import { describe, expect, it } from 'vitest'
import { is_x_scroll } from './swipe-utilities'

describe('is_x_scroll', () => {
  it('uses the same vertical tolerance regardless of horizontal distance', () => {
    expect(is_x_scroll(40, 14)).toBe(true)
    expect(is_x_scroll(40, 15)).toBe(false)
    expect(is_x_scroll(1000, 14)).toBe(true)
    expect(is_x_scroll(1000, 15)).toBe(false)
  })

  it('applies the vertical tolerance symmetrically', () => {
    expect(is_x_scroll(500, -14)).toBe(true)
    expect(is_x_scroll(500, 16)).toBe(false)
  })
})