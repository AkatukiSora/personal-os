# UI validation lessons

Use for responsive layout, text scaling, browser screenshots, focus visibility, and form controls. Validate the actual rendered page; an axe pass or a zero-overflow summary alone is not sufficient.

## Reflow and overflow

- Separate text scaling, browser zoom, and viewport width. CSS `rem` media-query thresholds use the initial font-size basis, not the page's computed root size; compare the layout with `matchMedia()` instead of deriving the breakpoint from the scaled root.
- `scrollWidth > clientWidth` detects scrollable overflow, not whether visible text is clipped or overlapping. Inspect element/ancestor rectangles, grid tracks, and text ranges; use the rendered screenshot to resolve ambiguity. Do not hide overflow or exclude visible elements to silence a checker.
- For narrow flex rows, include anonymous text flex items in the measurement. A fixed checkbox plus gap can leave less than one glyph's width; if the label cannot wrap, switch that row to a narrow-layout arrangement rather than shrinking shared tokens.
- For soft-wrapped textareas, inspect horizontal and vertical behavior separately. A lane-specific `overflow-x: hidden` may work only when wrapping is enabled and long text has no horizontal loss; do not apply it to inputs that need horizontal scrolling.

## Screenshots and focus

- DOM measurements and screenshots are separate evidence. After text scaling, read layout metrics and capture an explicit clip through the full content height; an unclipped `captureBeyondViewport` image can omit the bottom of a long page.
- When `scrollHeight` and CDP `cssContentSize.height` differ, record both and re-read DOM geometry immediately before and after capture. Screenshot capture can change scrollbar/client width and reflow text; matching PNG IHDR and clip intervals alone does not prove the same measured layout or a visible footer. Inspect the actual tail-bearing chunk, which may precede a final background-only chunk.
- Test keyboard focus by sending real Tab input and checking the computed outline/shadow after transitions settle. Evaluate translucent focus indicators composited against the actual background; axe success does not prove visible focus.
- Keep the original review image immutable when recapturing. Use a separate output directory for each re-review and label supplemental captures as such.

## Browser environment

- Confirm the actual browser, driver, font availability, and injected test script before claiming a browser/a11y run is available. For Japanese UI, inspect glyphs in the rendered image; a CLI version string or DOM text alone is not proof.
- Keep test-only fonts and axe assets pinned and outside the product image. Record an environment smoke separately from fixture coverage and end-to-end results.
