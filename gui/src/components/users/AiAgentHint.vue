<script setup lang="ts">
// AiAgentHint.vue: tells how to let an AI agent use Arkeep. It points the
// agent at /llms.txt, the API description, with a starter prompt to copy.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Bot, Check, Copy } from '@lucide/vue'

const { t } = useI18n()

const origin = window.location.origin
const llmsUrl = `${origin}/llms.txt`
const prompt = computed(() => t('apiTokens.aiAgent.prompt', { url: origin, llms: llmsUrl }))

const copied = ref(false)
const copyFailed = ref(false)

async function copyPrompt(): Promise<void> {
    try {
        await navigator.clipboard.writeText(prompt.value)
        copied.value = true
        copyFailed.value = false
    } catch {
        copyFailed.value = true
    }
}
</script>

<template>
    <Alert>
        <Bot class="size-4" />
        <AlertTitle>{{ t('apiTokens.aiAgent.title') }}</AlertTitle>
        <AlertDescription class="flex flex-col items-start gap-3">
            <p>
                {{ t('apiTokens.aiAgent.description') }}
                <a :href="llmsUrl" target="_blank" rel="noopener" class="font-medium underline underline-offset-4">/llms.txt</a>
            </p>
            <pre data-testid="ai-agent-prompt"
                class="w-full whitespace-pre-wrap break-words rounded-md border bg-muted px-3 py-2 font-mono text-xs text-foreground">{{ prompt }}</pre>
            <Button variant="outline" size="sm" @click="copyPrompt">
                <Check v-if="copied" class="size-4" />
                <Copy v-else class="size-4" />
                {{ copied ? t('apiTokens.aiAgent.copied') : t('apiTokens.aiAgent.copy') }}
            </Button>
            <p v-if="copyFailed" class="text-destructive">{{ t('apiTokens.aiAgent.copyFailed') }}</p>
        </AlertDescription>
    </Alert>
</template>
