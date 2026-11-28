# 0029. Translate the GUI with vue-i18n, English as the source locale

- **Status:** Proposed
- **Date:** 2026-11-28
- **Deciders:** Arkeep maintainers

## Context

The GUI was English-only: every label, hint, error and validation message lived
in the component that showed it. Readers of other languages had no way to use
the GUI at all, and no place in the code could serve as the list of strings to
translate.

Two constraints shape the solution. The GUI is embedded in the server binary
([0004](0004-single-server-binary-with-embedded-gui-and-migrations.md)), so the
messages must be bundled with the GUI — a translation service at runtime is not
an option. And every dependency is pinned exactly
([0013](0013-pin-and-verify-every-dependency.md)), so the i18n stack must be a
pinned library, not a floating one.

The scope is the GUI only: the server's API errors, the emails and the agent's
job logs stay English. They are read by programs and by mail clients, not in
the GUI's language.

## Decision

- **vue-i18n** (`11.4.18`, pinned) in Composition API mode (`legacy: false`).
  Messages are TypeScript modules in `gui/src/i18n/locales/`, one file per
  locale: they type-check with the rest of the GUI and need no build-time
  loader.
- **English is the source locale.** `en.ts` holds the copy the components used
  to hardcode, unchanged; it is also the fallback locale. A new or changed
  user-facing string is added to `en.ts` **and** to every supported locale in
  the same change.
- **Supported locales: `en` and `zh-CN`.** The locale is resolved at startup
  from, in order: the choice stored in `localStorage` (`arkeep:locale`), any
  `zh*` entry of `navigator.languages`, then `en`. The choice is mirrored on
  `<html lang>`, and dates and numbers are formatted with the UI locale
  (`toLocaleString(locale)`), not the browser's default.
- **Single-form plurals for Chinese.** `pluralizationRules` gives `zh-CN` one
  plural form, so every plural message is a single string there; English keeps
  vue-i18n's default plural rules.
- **Loud in development, quiet in production.** A missing key falls back to
  English; `missingWarn` and `fallbackWarn` are on in development only, so a
  forgotten key shows in the console before review and never in production.
- **Every user-facing string goes through `t()`.** The language picker sits in
  the user menu on signed-in pages (`NavUser`) and on the public pages (login,
  setup, error pages) through `LocaleToggle`. The document title follows the
  route's breadcrumb through the same messages.
- **Tests assert English.** The test setup pins the locale to `en`
  (`src/test/setup.ts`) and mounts every page with the app's i18n instance
  (`src/test/mount.ts`), so a test that wants another locale calls
  `setLocale()` first.

## Consequences

- Adding or changing a string now touches two locale files. A key missing from
  a non-English locale falls back to English at runtime instead of failing the
  build; parity is a review rule, not a test.
- Both locale modules are bundled into the server binary
  ([0004](0004-single-server-binary-with-embedded-gui-and-migrations.md)).
  Adding a language means one new module plus entries in `SUPPORTED_LOCALES`
  and `LOCALE_LABELS`.
- Reviewers check two rules on GUI changes: no hardcoded user-facing English in
  components, and new keys present in both locale files.
- The existing suite keeps asserting English copy and needs no change beyond
  the mount helper; a test that changes the locale must restore it, which the
  setup's `beforeEach` does for every test.
- Server, agent, email and API messages remain English; translating them would
  need its own ADR, because their delivery and fallback differ from the GUI's.

## Alternatives considered

- **A hand-rolled strings map or per-language components** — no interpolation
  or pluralization, and every new string needs bespoke wiring.
- **JSON or ICU message files through `@intlify/unplugin-vue-i18n`** — an extra
  build-time plugin to load the same data the TypeScript modules carry, without
  type checking.
- **A hosted translation platform (Crowdin, Weblate) with exported JSON** — an
  external pipeline to maintain for two locales; it can be added later without
  changing the runtime API.
- **Translating the server and agent messages too** — triples the scope and
  couples email and log wording to the GUI's locale, which is not what the
  readers of those messages chose.

## References

- Pull request: add English and Simplified Chinese support to the GUI.
- `gui/src/i18n/index.ts`, `gui/src/i18n/locales/en.ts`,
  `gui/src/i18n/locales/zh-CN.ts`.
- `gui/src/components/shared/LocaleToggle.vue`,
  `gui/src/components/shared/NavUser.vue`, `gui/src/App.vue`.
- `gui/src/test/mount.ts`, `gui/src/test/setup.ts`.
