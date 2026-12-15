# panel — brand assets

The logo files need no font: the wordmark is converted to outlines.
The fonts folder is for the UI, plus Quicksand in case you set the name as live text.

## Files

| File | Use |
|---|---|
| `panel-logo.svg` | Mark + wordmark, for 28 px tall and up. Uses `currentColor` — set `color` in CSS. |
| `panel-logo-small.svg` | Same, heavier, for under 28 px (sidebar, header). Word and outline thickened together. |
| `panel-logo-ink.svg`, `-white.svg` (and `-small-` versions) | Fixed colour, for places without CSS (email, docs). |
| `panel-mark.svg` | Toggle only, outlined. Use at 20 px tall and up. |
| `panel-mark-solid.svg` | Toggle only, solid. Use below 20 px tall — the outline fills in. |
| `panel-wordmark.svg` | Word only. |
| `panel-icon.svg`, `icon-192.png`, `icon-512.png` | App / PWA icon: the panel app's, a #1E7FE8 to #084FA8 gradient, a white pill 70% wide with a #0A5CBA knob (since panel 1.137.1). The PNGs are rendered from the SVG. |
| `apple-touch-icon.png` | 180 × 180, square — iOS applies its own rounding. The app's icon scaled down (panel-app's `assets/images/icon.png`); `web/brand/` ships the same file. |
| `favicon.svg` | Follows the browser's light/dark theme. |
| `favicon-32.png` | Fallback for browsers without SVG favicons. |
| `fonts/` | IBM Plex Sans + Mono for the UI; Quicksand 400/600, the brand face. Latin subset, OFL licence. |

## Embedding

```html
<link rel="icon" href="/brand/favicon.svg" type="image/svg+xml">
<link rel="icon" href="/brand/favicon-32.png" sizes="32x32">
<link rel="apple-touch-icon" href="/brand/apple-touch-icon.png">
<link rel="stylesheet" href="/brand/fonts/fonts.css">
```

Inline the logo so it inherits colour and follows dark mode:

```html
<a class="brand" href="/">
  <!-- paste panel-logo.svg here -->
</a>
```

```css
.brand svg { height: 22px; width: auto; color: var(--tx); }   /* use panel-logo-small.svg here */
```

Height is the only thing to set. The SVG's viewBox includes the `p` descender
and the `l` ascender. Sidebar: `panel-logo-small.svg` at 22 px. Sign-in screen:
`panel-logo.svg` at around 40 px. The switch-over is about 28 px.

If you use `<img src="panel-logo.svg">` instead, `currentColor` resolves to black.
Use the `-ink` or `-white` file in that case.

## Rules

- Keep the knob on the right. It is a switch that is **on**.
- Minimum clear space around the lockup: the height of the knob.
- The word is Quicksand 400 (600 in the small version), with its stems as thick as
  the toggle's outline. Don't set it in another font, add a colour to the knob, or put the mark
  in a box except for the app icon.
- The mark's height equals the wordmark's cap height; the gap is 0.26 em.
  Both are already built into `panel-logo.svg`.

## UI type

Quicksand is for the logo only — it's too soft for tables and forms. The UI stays in Plex:

```css
body { font-family: var(--font-sans); }
code, .mono { font-family: var(--font-mono); }
```

IBM Plex and Quicksand are licensed under the SIL Open Font License 1.1 — free to
embed and ship; keep the `OFL-*.txt` files alongside them.
