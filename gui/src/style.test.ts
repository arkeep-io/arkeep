/// <reference types="node" />
import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

// Read from disk: Vitest replaces CSS imports, ?raw included, with an empty string.
// Vitest runs from gui/ (where its config is).
const css = readFileSync(`${process.cwd()}/src/style.css`, 'utf8')

// Contrast of the colour tokens in style.css, per WCAG 2.2: 4.5:1 for text,
// 3:1 for the boundaries of controls and for focus indicators (1.4.11).
// OKLCH is converted to linear sRGB (Björn Ottosson's matrices), which is what
// the relative luminance formula needs.

type RGB = [number, number, number]

function oklchToLinearRGB(l: number, c: number, h: number): RGB {
  const a = c * Math.cos((h * Math.PI) / 180)
  const b = c * Math.sin((h * Math.PI) / 180)
  const l_ = (l + 0.3963377774 * a + 0.2158037573 * b) ** 3
  const m_ = (l - 0.1055613458 * a - 0.0638541728 * b) ** 3
  const s_ = (l - 0.0894841775 * a - 1.291485548 * b) ** 3
  const clamp = (x: number) => Math.min(Math.max(x, 0), 1)
  return [
    clamp(4.0767416621 * l_ - 3.3077115913 * m_ + 0.2309699292 * s_),
    clamp(-1.2684380046 * l_ + 2.6097574011 * m_ - 0.3413193965 * s_),
    clamp(-0.0041960863 * l_ - 0.7034186147 * m_ + 1.707614701 * s_),
  ]
}

function luminance([r, g, b]: RGB): number {
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function ratio(a: RGB, b: RGB): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number]
  return (hi + 0.05) / (lo + 0.05)
}

function tokens(selector: ':root' | '.dark'): Map<string, RGB> {
  const start = css.indexOf(`\n${selector} {`)
  const block = css.slice(start, css.indexOf('\n}', start))
  const out = new Map<string, RGB>()
  for (const m of block.matchAll(/--([\w-]+):\s*oklch\(([^)]*)\)/g)) {
    const [l, c, h] = m[2]!.split('/')[0]!.trim().split(/\s+/).map(Number) as [number, number, number]
    out.set(m[1]!, oklchToLinearRGB(l, c, h))
  }
  return out
}

const TEXT: [string, string][] = [
  ['primary-foreground', 'primary'],
  ['primary-text', 'background'],
  ['primary-text', 'card'],
  ['accent-foreground', 'accent'],
  ['sidebar-accent-foreground', 'sidebar-accent'],
  ['muted-foreground', 'card'],
  ['muted-foreground', 'background'],
  // Error text, and on a white card also white text on a destructive button
  ['destructive', 'card'],
  ['destructive', 'background'],
  ...['healthy', 'warning', 'failing', 'stale', 'running', 'idle'].flatMap((s): [string, string][] => [
    [`status-${s}`, 'card'],
    [`status-${s}`, `status-${s}-soft`],
  ]),
]

const NON_TEXT: [string, string][] = [
  ['input-border', 'card'],
  ['input-border', 'background'],
  ['ring', 'card'],
  ['ring', 'background'],
  ['sidebar-ring', 'sidebar'],
  ...['healthy', 'warning', 'failing', 'stale', 'running', 'idle'].map((s): [string, string] => [`status-${s}-solid`, 'card']),
]

describe.each([':root', '.dark'] as const)('colour tokens in %s', (selector) => {
  const t = tokens(selector)

  it.each(TEXT)('%s on %s reaches 4.5:1', (fg, bg) => {
    expect(t.has(fg) && t.has(bg)).toBe(true)
    expect(ratio(t.get(fg)!, t.get(bg)!)).toBeGreaterThanOrEqual(4.5)
  })

  it.each(NON_TEXT)('%s on %s reaches 3:1', (fg, bg) => {
    expect(t.has(fg) && t.has(bg)).toBe(true)
    expect(ratio(t.get(fg)!, t.get(bg)!)).toBeGreaterThanOrEqual(3)
  })
})

describe.each([':root', '.dark'] as const)('token declarations in %s', (selector) => {
  // A missing semicolon does not fail the build: the browser reads the next
  // line as part of the value and drops both tokens, silently.
  it('end every declaration with a semicolon', () => {
    const start = css.indexOf(`\n${selector} {`)
    const block = css.slice(start, css.indexOf('\n}', start))
    const unterminated = block
      .split('\n')
      .map((line) => line.replace(/\/\*.*?\*\//g, '').trim())
      .filter((line) => line.startsWith('--') && !line.endsWith(';'))
    expect(unterminated).toEqual([])
  })
})
