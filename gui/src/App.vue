<script setup lang="ts">
import { watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { ConfigProvider } from 'reka-ui'

const route = useRoute()
const { t, locale } = useI18n()

// Keep the tab title in sync with both the current route and the UI language.
watchEffect(() => {
  const breadcrumbs = route.matched
    .map((r) => r.meta.breadcrumb as string | undefined)
    .filter(Boolean) as string[]

  document.title = breadcrumbs.length > 0
    ? `Arkeep | ${t(breadcrumbs[breadcrumbs.length - 1])}`
    : 'Arkeep'
})
</script>

<template>
  <!-- Reka UI components (the date picker's month and weekday names) follow
       the UI language. -->
  <ConfigProvider :locale="locale">
    <RouterView />
  </ConfigProvider>
</template>
