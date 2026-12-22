---
name: scribe
description: Your knowledge base, written by your tools.
colors:
  bg-paper: "#f5f5f2"
  bg-surface: "#ecebe7"
  ink-primary: "#080a09"
  ink-body: "#525653"
  ink-muted: "#626862"
  accent-blue: "#003cdf"
  accent-wordmark: "#003ec7"
  accent-soft: "#e8edff"
  sage-bg: "#d3dcd0"
  sage-ink: "#42543f"
  sage-link: "#4e644b"
  chip-bg: "#e4e4df"
  code-bg: "#e6e6e1"
  code-ink: "#50554f"
  rule: "#dededa"
  faq-bg: "#e5e5e0"
  faq-hover: "#ddddd7"
  warn: "#854604"
  bg-paper-dark: "#111316"
  bg-surface-dark: "#181b20"
  ink-primary-dark: "#f2f3f0"
  ink-body-dark: "#b1b6b3"
  ink-muted-dark: "#9da39f"
  accent-blue-dark: "#7ea4ff"
  accent-soft-dark: "#182238"
  sage-bg-dark: "#1e2820"
  sage-ink-dark: "#a4c39f"
  chip-bg-dark: "#25282e"
  rule-dark: "#32363b"
  warn-dark: "#ffc481"
  term-bg: "#0b0d11"
  term-ink: "#d4d7d6"
  term-muted: "#999f9b"
  term-bracket: "#393e43"
  term-link: "#82aaff"
  term-ok: "#9bb896"
  team-bg: "#0b0e1c"
  team-headline: "#f6f6f3"
  team-body: "#acb0be"
  team-tag-bg: "#343744"
  team-tag-ink: "#c5c8d5"
  team-btn-bg: "#1c2031"
  team-btn-ink: "#b7b8c7"
typography:
  display:
    fontFamily: "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif"
    fontSize: "clamp(34px, 5vw, 52px)"
    fontWeight: 400
    lineHeight: 1.12
    letterSpacing: "-0.036em"
  headline:
    fontFamily: "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif"
    fontSize: "28px"
    fontWeight: 400
    lineHeight: "36px"
    letterSpacing: "-0.02em"
  guide-title:
    fontFamily: "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif"
    fontSize: "clamp(36px, 4.2vw, 54px)"
    fontWeight: 500
    lineHeight: 1.08
    letterSpacing: "-0.045em"
  title:
    fontFamily: "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif"
    fontSize: "15px"
    fontWeight: 500
    lineHeight: "22px"
    letterSpacing: "normal"
  body:
    fontFamily: "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif"
    fontSize: "16px"
    fontWeight: 400
    lineHeight: "24px"
    letterSpacing: "normal"
  label:
    fontFamily: "-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif"
    fontSize: "14px"
    fontWeight: 400
    lineHeight: "20px"
    letterSpacing: "normal"
  mono:
    fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, 'Liberation Mono', 'Courier New', monospace"
    fontSize: "12px"
    fontWeight: 400
    lineHeight: "20px"
    letterSpacing: "normal"
rounded:
  xs: "4px"
  sm: "6px"
  md: "10px"
  lg: "14px"
spacing:
  xs: "8px"
  sm: "14px"
  md: "24px"
  lg: "36px"
  section: "120px"
components:
  button-dark:
    backgroundColor: "{colors.ink-primary}"
    textColor: "{colors.bg-paper}"
    rounded: "{rounded.sm}"
    padding: "8px 14px"
    height: "36px"
  button-team:
    backgroundColor: "{colors.team-btn-bg}"
    textColor: "{colors.team-btn-ink}"
    rounded: "{rounded.sm}"
    padding: "8px 14px"
    height: "36px"
  tag:
    backgroundColor: "{colors.sage-bg}"
    textColor: "{colors.sage-ink}"
    typography: "{typography.label}"
    rounded: "{rounded.sm}"
    padding: "3px 8px"
  tag-team:
    backgroundColor: "{colors.team-tag-bg}"
    textColor: "{colors.team-tag-ink}"
    typography: "{typography.label}"
    rounded: "{rounded.sm}"
    padding: "3px 8px"
  card:
    backgroundColor: "{colors.bg-surface}"
    textColor: "{colors.ink-body}"
    rounded: "{rounded.md}"
    padding: "16px 18px"
  question-row:
    backgroundColor: "{colors.bg-surface}"
    textColor: "{colors.ink-primary}"
    rounded: "{rounded.md}"
    padding: "13px 15px"
  question-row-selected:
    backgroundColor: "{colors.bg-paper}"
    textColor: "{colors.ink-primary}"
  command-chip:
    backgroundColor: "{colors.chip-bg}"
    textColor: "{colors.ink-primary}"
    typography: "{typography.mono}"
    rounded: "8px"
    padding: "4px 5px 4px 14px"
  terminal:
    backgroundColor: "{colors.term-bg}"
    textColor: "{colors.term-ink}"
    typography: "{typography.mono}"
    rounded: "12px"
    padding: "18px 20px"
  faq-item:
    backgroundColor: "{colors.faq-bg}"
    textColor: "{colors.ink-primary}"
    rounded: "{rounded.sm}"
    padding: "12px 16px"
  table-cell:
    textColor: "{colors.ink-body}"
    padding: "12px 16px"
---

# Design System: scribe

This file describes every page under `site/public/` except the social card (`og-card.html`). The source of truth is `site.css` (tokens and shared parts), then `guides.css` (Setup, Machines, Compare), `models.css` (Models), and the `<style>` block in `index.html`. If this file and the CSS disagree, the CSS is right and this file needs an update.

## Overview

**Creative North Star: "The Lab Notebook"**

scribe's site behaves like a careful researcher's bound notebook: dated, measured, and unwilling to assert anything it can't back with a figure. The page is quiet off-white paper with near-black ink. What stands out is the evidence: dark terminal panels showing a question and its answer, measured numbers, and one blue that marks what to do next.

It is treated as a tool, not a campaign: the design serves the message and restraint is the floor. It rejects the four anti-references in PRODUCT.md: the **generic SaaS template**, **AI-startup slop**, **corporate/enterprise**, and **over-designed editorial**.

Two themes are first-class. Each color token is a `light-dark()` pair, chosen by the system setting or by `data-theme` on `:root`. In dark mode the blue gets lighter so it stays readable.

**Key Characteristics:**
- Evidence over adjectives: real questions, real terminal output, and measured numbers.
- Off-white paper and near-black ink, with one action color (Prompt Blue) and a quiet sage for labels.
- Large, light, tightly tracked headings in the reader's own system font. No webfonts.
- Flat surfaces separated by hairlines and one-step tints. Shadow belongs to dark evidence panels and the videos.
- Light and dark themes defined together with `light-dark()`, and reduced motion honored.

## Colors

A near-neutral palette in hex, with one saturated blue and a muted sage. Values are given as light / dark.

### Primary
- **Prompt Blue** (`accent-blue`, `#003cdf` / `#7ea4ff`): links, the selected question row, focus rings, the current page in the guide navigation, and the first line of the hero heading. The wordmark uses its own near-identical `#003ec7` in light mode. `accent-soft` (`#e8edff` / `#182238`) is the faint wash behind highlighted diagram nodes.

### Secondary
- **Sage** (`sage-bg` `#d3dcd0` / `#1e2820`, with `sage-ink` `#42543f` / `#a4c39f`): section tags, step numbers, and small badges. `sage-link` (`#4e644b` / `#a4c39f`) marks a successful copy and an occasional secondary link.

### Neutral
- **Paper** (`bg-paper`, `#f5f5f2` / `#111316`): the page background, and the fill of the selected row and cost cards.
- **Surface** (`bg-surface`, `#ecebe7` / `#181b20`): cards, question rows, prompt boxes, and table headers. `models.css` shifts it slightly and adds its own `bg-card`.
- **Ink** (`ink-primary`, `#080a09` / `#f2f3f0`): headings, card titles, and the dark button. **Body Ink** (`ink-body`, `#525653` / `#b1b6b3`): prose. **Muted Ink** (`ink-muted`, `#626862` / `#9da39f`): captions and small metadata.
- **Rule** (`rule-color`, `#dededa` / `#32363b`): section dividers and table lines. Cards use `card-border`, a 9% black or 12% white hairline.
- **Chip, Code, and FAQ fills** (`chip-bg`, `code-bg`, `faq-bg`): one-step tints of the paper for the install command, inline code, and FAQ rows.
- **Warn** (`#854604` / `#ffc481`): cautionary text only.

### Dark panels
These stay dark in both themes.
- **Terminal:** `term-bg` `#0b0d11`, `term-ink` `#d4d7d6`, `term-muted` `#999f9b`, with `#82aaff` for prompts and links and `#9bb896` for success.
- **Teams band:** `team-bg` `#0b0e1c` across the full width, with its own headline, body, tag, and button colors.

### Named Rules
**The One Action Color Rule.** Prompt Blue marks what you can act on, what is selected, and one phrase in the hero. Sage only labels and confirms. There is no third accent hue; add emphasis with size, weight, or a number instead.

**The Quiet Paper Rule.** The page background is `#f5f5f2`: off-white with a trace of warmth. Don't whiten it to `#fff`, and don't push it further toward beige or cream.

## Typography

**Display and Body Font:** `-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif`
**Mono Font:** `ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, 'Liberation Mono', 'Courier New', monospace`

No webfonts are loaded. The names after the first two are fallbacks for other systems, so Macs show the Apple system font.

**Character:** one neutral sans carries headings, prose, and controls. The mono is a second voice for anything a machine printed or a reader will type.

### Hierarchy
- **Display** (400, `clamp(34px, 5vw, 52px)`, line height 1.12, tracking −0.036em): the homepage heading. Its first line is Prompt Blue, its second Ink. It gets smaller below 820px.
- **Headline** (400, 28px/36px, tracking −0.02em; 24px/30px on phones): homepage section headings.
- **Guide title** (500, `clamp(36px, 4.2vw, 54px)`, tracking −0.045em): the `h1` on Setup, Machines, and Compare. Their `h2` is 28px at 500. The Models title is 42px at 400.
- **Title** (500, 15px/22px): card and step titles.
- **Body** (400, 16px/24px): prose. Text inside cards is 14px/20px.
- **Label** (400, 14px/20px, sentence case): section tags and navigation links.
- **Mono** (400, 12–14px): terminals, commands, paths, inline code, and table figures. The 11px scope line above each question is mono too.

### Named Rules
**The Two-Voice Rule.** The system sans is for people; the monospace is for machine output, commands, paths, and measured figures. Don't set prose in mono to look technical.

**The Light Headline Rule.** Large headings get their weight from size and tight tracking, not from bold. Homepage headings are 400 and guide headings 500.

**The One Tag Rule.** A section gets at most one sage tag above its heading, and never a second eyebrow with it.

The older blue uppercase mono kicker (`.s__eyebrow`) survives only inside the homepage's Reference panels. Don't use it in new sections.

## Layout

- **Homepage:** a centered reading column up to 988px, with the header up to 1200px. The hero is centered; every other section is left-aligned with a lead of about 540–620px. Sections sit 118–120px apart, and Lookup and Setup open with a hairline.
- **Paired sections:** short cards on the left and a dark panel on the right, in two nearly equal columns with a 32px gap. They stack at 820px.
- **Guides:** a content column plus a 260px "On this page" column that stays in view, up to 1200px in total. Below 960px the contents list becomes a bar under the header.
- **Models:** the same idea at 1120px, with a 220px contents column.
- **Depth on demand:** long reference material sits in closed `<details class="surface">` panels near the end of the homepage.

## Elevation & Depth

Flat by default. Surfaces are told apart by hairlines and one-step tints, not by ambient shadow.

### Shadow Vocabulary
- **Evidence** (`--shadow-terminal`: `0 16px 40px rgb(0 0 0 / 14%)`): terminals, the answer panel, the install code card, and the videos.
- **Card hover** (`--shadow-card-hover`: `0 4px 14px oklch(20% 0.012 250 / 0.06)`): only on hover, on feature cards in the Reference panels, with a 1px lift.

### Named Rules
**The Flat-At-Rest Rule.** Cards, tags, rows, and tables are flat. Only evidence (terminals, the code card, the videos) carries a shadow at rest.

## Shapes

Corners are small and tied to size: 4px for inline code, 6px for buttons, tags, and FAQ rows, 8px for the install command, 10px for cards, rows, and guide tables, 12px for terminals and cost cards, and 14px for the largest panels. Terminals add a 6px translucent border that reads as a frame. Square brackets drawn in hairlines mark the quoted answer inside a terminal. Fully round pills remain only in the Reference panels.

## Components

### Buttons
- **Dark:** Ink fill with Paper text, 36px high, 6px radius, 14px at weight 400. It is the main action. It moves down 1px when pressed.
- **Team:** the same shape in the Teams band's own colors.
- **Text links with arrows:** secondary actions. The arrow slides 3px on hover.
- **Copy buttons:** small and hairline-bordered, placed at the top right of the block they copy.

### Tags
- Sage fill, sage ink, 6px radius, 3px 8px padding, sentence case. Static. The Teams band uses `tag-team`.

### Cards and rows
- **Card:** Surface fill, hairline border, 10px radius, 14–18px padding, with a 15px title over 14px text. Setup steps add a 24px sage number tile.
- **Cost card:** Paper fill and a 12px radius, led by a large light figure.
- **FAQ row:** a `<details>` on the FAQ tint with a plus or minus sign and no border.

### Question showcase (signature component)
- Four question rows on the left and one dark answer panel on the right. The selected row turns to Paper with a Prompt Blue border and a short blue line that joins it to the panel. Below 860px each answer opens under its question.

### Terminal (signature component)
- A dark panel with a muted title, small chips at the top right, a blue prompt, and a bracketed answer. It shows a real scribe lookup or run; label it when an example is illustrative. The window bar with three dots appears only in the Reference panels.

### Tables
- **Guides:** `.table-scroll` draws the border and 10px radius and scrolls sideways. The cells carry the space: 12px 16px, or 10px on small screens. The wrapper has no padding on purpose, so header fills and row lines reach the border.
- **Models:** `.data-table` inside `.table-card`, with mono figures aligned right. Rows become stacked blocks on phones.

### Navigation
- Plain 14px links, with an underline that grows from the left on hover, and a 34px theme button. The header scrolls away on the homepage and stays in view on the Setup, Machines, and Compare pages, where the current page is Prompt Blue at weight 600.

### Footer engraving
- A wide engraved illustration closes every page. It blends into the paper in light mode and is inverted and dimmed in dark mode.

## Do's and Don'ts

### Do:
- **Do** use the tokens in `site/public/site.css`; every page loads it. Define a new color as a `light-dark()` pair there.
- **Do** keep Prompt Blue for links, selection, focus, and the one hero phrase.
- **Do** set commands, paths, terminal output, and table figures in mono, with `tabular-nums` where figures line up.
- **Do** keep the global `:focus-visible` ring (2px Prompt Blue, 3px offset) on every interactive element.
- **Do** keep prose columns narrow: about 540–640px for homepage and section leads.
- **Do** check both themes for WCAG 2.2 AA contrast, and check the layout at phone width.

### Don't:
- **Don't** ship the generic SaaS template: no gradient hero, identical icon cards, decorative hero metrics, or logo wall.
- **Don't** drift into AI-startup slop: no purple gradients, glassmorphism, emoji bullets, or `background-clip: text`.
- **Don't** go corporate: no stock photography, navy-and-gold, or buzzwords. The dark Teams band is the one navy surface.
- **Don't** go over-designed editorial: no display serif, drop caps, or broadsheet grid.
- **Don't** add a third accent hue, whiten the page to `#fff`, or warm it into cream.
- **Don't** put a shadow on a resting card, or use a colored side stripe on cards, callouts, or list items.
