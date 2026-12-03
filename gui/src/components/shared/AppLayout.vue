<script setup lang="ts">
import AppSidebar from "@/components/shared/AppSidebar.vue"
import NotificationBell from "@/components/shared/NotificationBell.vue"
import {
    Breadcrumb,
    BreadcrumbItem,
    BreadcrumbLink,
    BreadcrumbList,
    BreadcrumbPage,
    BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Separator } from "@/components/ui/separator"
import {
    SidebarInset,
    SidebarProvider,
    SidebarTrigger,
} from "@/components/ui/sidebar"
import { computed } from "vue"
import { useRoute } from "vue-router"
import { useI18n } from "vue-i18n"
import { useAuthStore } from "@/stores/auth"

type Crumb = {
    label: string
    to?: { name?: string; path?: string; params?: Record<string, any>; query?: Record<string, any> }
}

const route = useRoute()
const { t } = useI18n()
// In-app notifications are created for administrators only: the read-only
// user role would only ever see an empty bell.
const auth = useAuthStore()


const breadcrumbs = computed<Crumb[]>(() => {
    return route.matched
        .filter((r) => r.meta?.breadcrumb)
        .map((r) => {
            const raw = r.meta.breadcrumb as string | ((route: any) => string)
            const key = typeof raw === "function" ? raw(route) : raw

            return {
                label: t(key),
                to: r.name
                    ? { name: r.name as string, params: route.params, query: route.query }
                    : { path: r.path, query: route.query },
            }
        })
})
</script>

<template>
    <SidebarProvider class="h-screen overflow-hidden">
        <!-- Skip link: visible only on keyboard focus, jumps past sidebar nav -->
        <a href="#main-content"
            class="sr-only focus:not-sr-only focus:fixed focus:top-4 focus:left-4 focus:z-50 focus:px-4 focus:py-2 focus:bg-background focus:border focus:rounded-md focus:text-sm focus:font-medium focus:shadow-md">
            {{ t('common.skipToContent') }}
        </a>
        <AppSidebar />
        <SidebarInset class="flex flex-col min-h-0">
            <header class="flex items-center h-16 gap-2 shrink-0 border-b px-4">
                <SidebarTrigger class="-ml-1" :aria-label="t('common.toggleSidebar')" />
                <Separator orientation="vertical" class="mr-2 data-[orientation=vertical]:h-4" />
                <Breadcrumb>
                    <BreadcrumbList>
                        <template v-for="(c, i) in breadcrumbs" :key="i">
                            <BreadcrumbItem>
                                <BreadcrumbPage v-if="i === breadcrumbs.length - 1">
                                    {{ c.label }}
                                </BreadcrumbPage>

                                <BreadcrumbLink v-else>
                                    <RouterLink v-if="c.to" :to="c.to">
                                        {{ c.label }}
                                    </RouterLink>
                                    <span v-else>{{ c.label }}</span>
                                </BreadcrumbLink>
                            </BreadcrumbItem>

                            <BreadcrumbSeparator v-if="i < breadcrumbs.length - 1" />
                        </template>
                    </BreadcrumbList>
                </Breadcrumb>
                <div v-if="auth.isAdmin" class="ml-auto">
                    <NotificationBell />
                </div>
            </header>
            <div id="main-content" class="flex-1 overflow-y-auto">
                <!-- Keyed on the route params: the detail pages load their
                     object once, for the id they were created with, so going
                     from one object's page straight to another's must create
                     the page again. A query change keeps the page. -->
                <RouterView v-slot="{ Component, route: viewRoute }">
                    <component :is="Component" :key="JSON.stringify(viewRoute.params)" />
                </RouterView>
            </div>
        </SidebarInset>
    </SidebarProvider>
</template>