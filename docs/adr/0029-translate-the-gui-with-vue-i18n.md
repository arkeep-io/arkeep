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
messages must be bundled with the GUI - a translation service at runtime is not
an option. And every dependency is pinned exactly
([0013](0013-pin-and-verify-every-dependency.md)), so the i18n stack must be a
pinned library, not a floating one.

The scope is the GUI only: the server's API errors, the emails and the agent's
job logs stay English. They are read by programs and by mail clients, not in
the GUI's language. Text the server writes and the GUI shows as it is stays
English too: the notification feed (bell), the results of the SMTP, webhook and
notification provider tests, job and destination errors, and job log lines.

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
  `<html lang>`. Dates and numbers are always formatted with the UI locale
  (`toLocaleString(locale)`), never the browser's default, so a screen does
  not mix two formats; Reka UI components (the date picker) get the same
  locale through a `ConfigProvider` in `App.vue`, and cron descriptions
  through the matching cronstrue locale (`lib/cron.ts`).
- **Single-form plurals for Chinese.** `pluralizationRules` gives `zh-CN` one
  plural form, so every plural message is a single string there; English keeps
  vue-i18n's default plural rules.
- **Loud in development, quiet in production.** A missing key falls back to
  English; `missingWarn` and `fallbackWarn` are on in development only, so a
  forgotten key shows in the console before review and never in production.
- **Every user-facing string goes through `t()`.** The language picker sits in
  the user menu on signed-in pages (`NavUser`) and on the public pages (login,
  setup, error pages) through `LocaleToggle`. The document title follows the
  route's breadcrumb through the same messages. Text that is built in script
  (validation messages, chart labels) is translated when it is shown, not when
  the component is set up, so it follows a language change without a reload.
- **Tests assert English.** The test setup pins the locale to `en`
  (`src/test/setup.ts`) and mounts every page with the app's i18n instance
  (`src/test/mount.ts`), so a test that wants another locale calls
  `setLocale()` first. `src/i18n/keys.test.ts` checks that every literal key
  in the GUI (`t('…')`, `<i18n-t keypath>`, route breadcrumbs) exists in
  `en.ts`.

## Consequences

- Adding or changing a string now touches every locale file. `zh-CN.ts` is
  typed against the English schema (`MessageSchema`), so a key missing from it
  fails the type check (`vue-tsc` in `pnpm build`); a key used in the code but
  missing from `en.ts` fails `keys.test.ts`.
- Both locale modules are bundled into the server binary
  ([0004](0004-single-server-binary-with-embedded-gui-and-migrations.md)).
  Adding a language means one new module typed against `MessageSchema`,
  entries in `SUPPORTED_LOCALES` and `LOCALE_LABELS`, a plural rule if the
  language needs one, and its cronstrue locale in `lib/cron.ts`.
- Reviewers check one rule the tests cannot: no hardcoded user-facing English
  in components, including the attributes screen readers announce
  (`aria-label`, `sr-only` text).
- The existing suite keeps asserting English copy and needs no change beyond
  the mount helper; a test that changes the locale must restore it, which the
  setup's `beforeEach` does for every test.
- Server, agent, email and API messages remain English; translating them would
  need its own ADR, because their delivery and fallback differ from the GUI's.

## Alternatives considered

- **A hand-rolled strings map or per-language components** - no interpolation
  or pluralization, and every new string needs bespoke wiring.
- **JSON or ICU message files through `@intlify/unplugin-vue-i18n`** - an extra
  build-time plugin to load the same data the TypeScript modules carry, without
  type checking.
- **A hosted translation platform (Crowdin, Weblate) with exported JSON** - an
  external pipeline to maintain for two locales; it can be added later without
  changing the runtime API.
- **Translating the server and agent messages too** - triples the scope and
  couples email and log wording to the GUI's locale, which is not what the
  readers of those messages chose.

## References

- Issue #476, pull request #548.
- `gui/src/i18n/index.ts`, `gui/src/i18n/locales/en.ts`,
  `gui/src/i18n/locales/zh-CN.ts`.
- `gui/src/components/shared/LocaleToggle.vue`,
  `gui/src/components/shared/NavUser.vue`, `gui/src/App.vue`.
- `gui/src/test/mount.ts`, `gui/src/test/setup.ts`.
