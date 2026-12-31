import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { Separator } from '@/components/ui/separator'

import {
  SettingsControlGroup,
  SettingsSwitchField,
} from '../components/settings-form-layout'
import { ChatCacheDiagnostics } from './chat-cache-diagnostics'

const cacheMode = z.enum(['off', 'observe', 'preserve'])
const cacheSettings = z.object({
  mode: cacheMode,
  user_agent_contains: z.string().optional(),
  developer_breakpoint: z.boolean().optional(),
  derive_conversation_key: z.boolean().optional(),
})
const policySchema = z.object({ workbuddy_cache: cacheSettings.optional() })
const cacheScope = z.object({
  enabled: z.literal(true),
  all_channels: z.literal(false),
  channel_ids: z.array(z.int().positive()).min(1),
  model_patterns: z.array(z.string().trim().min(1)).min(1),
})
type CacheSettings = z.infer<typeof cacheSettings>
type Policy = z.infer<typeof policySchema>

function parsePolicy(value: string): Policy | null {
  try {
    const policy: Policy = JSON.parse(value.trim() || '{}')
    // Keep the original object, including unknown fields at both levels.
    return policySchema.safeParse(policy).success ? policy : null
  } catch {
    return null
  }
}

type WorkBuddyCacheSettingsProps = {
  value: string
  onChange: (value: string) => void
}

export function WorkBuddyCacheSettings(props: WorkBuddyCacheSettingsProps) {
  const { t } = useTranslation()
  const id = useId()
  const policy = parsePolicy(props.value)
  const eligible = cacheScope.safeParse(policy).success
  const cache: CacheSettings = policy?.workbuddy_cache ?? { mode: 'off' }
  const labels = {
    off: t('Off'),
    observe: t('Observe'),
    preserve: t('Preserve'),
  }

  function update(change: Partial<CacheSettings>) {
    if (!policy) return
    const next = { ...cache, ...change }
    // Preserve options always require an explicit opt-in after a mode change.
    if (next.mode !== cache.mode) {
      delete next.developer_breakpoint
      delete next.derive_conversation_key
    }
    const omitCache = next.mode === 'off' && Object.keys(next).length === 1
    const updated = {
      ...policy,
      workbuddy_cache: omitCache ? undefined : next,
    }
    props.onChange(JSON.stringify(updated, null, 2))
  }

  return (
    <SettingsControlGroup className='mt-2'>
      <FieldSet className='min-w-0'>
        <FieldLegend variant='label' id={id}>
          {t('WorkBuddy cache')}
        </FieldLegend>
        <FieldDescription id={`${id}-scope`}>
          {t(
            'Enable conversion, set all_channels to false and list New API channel IDs in channel_ids. Only Chat requests matching model_patterns qualify. Native Responses and Claude requests are unaffected.'
          )}
        </FieldDescription>
        {!policy && (
          <FieldError>
            {t('Fix the policy JSON or workbuddy_cache to edit cache options.')}
          </FieldError>
        )}
        <RadioGroup
          aria-labelledby={id}
          aria-describedby={`${id}-scope ${id}-modes`}
          className='flex flex-wrap gap-4'
          value={policy ? cache.mode : ''}
          disabled={!policy}
          onValueChange={(value) => update({ mode: cacheMode.parse(value) })}
        >
          {cacheMode.options.map((option) => (
            <FieldLabel
              key={option}
              htmlFor={`${id}-${option}`}
              className='has-data-disabled:opacity-50'
            >
              <RadioGroupItem
                id={`${id}-${option}`}
                value={option}
                disabled={!policy || (!eligible && option !== 'off')}
              />
              {labels[option]}
            </FieldLabel>
          ))}
        </RadioGroup>
        <FieldDescription id={`${id}-modes`}>
          {t(
            'Observe only collects diagnostics. Preserve keeps system and developer messages in place and forwards cache options.'
          )}
        </FieldDescription>
        {cache.mode !== 'off' && (
          <Field data-disabled={!eligible}>
            <FieldLabel htmlFor={`${id}-ua`}>
              {t('User-Agent contains')}
            </FieldLabel>
            <Input
              id={`${id}-ua`}
              aria-describedby={`${id}-ua-help`}
              autoComplete='off'
              disabled={!eligible}
              value={cache.user_agent_contains ?? ''}
              onChange={(event) =>
                update({ user_agent_contains: event.target.value || undefined })
              }
            />
            <FieldDescription id={`${id}-ua-help`}>
              {t(
                'Case-insensitive substring. Leave blank to include all matching Chat requests.'
              )}
            </FieldDescription>
          </Field>
        )}
        {cache.mode === 'preserve' && (
          <>
            <SettingsSwitchField
              controlId={`${id}-breakpoint`}
              label={t('Developer message breakpoint')}
              description={t(
                'Request an extra cache breakpoint only if the first developer text block is long enough. This may increase cache write costs.'
              )}
              disabled={!eligible}
              checked={cache.developer_breakpoint ?? false}
              onCheckedChange={(checked) =>
                update({ developer_breakpoint: checked || undefined })
              }
            />
            <SettingsSwitchField
              controlId={`${id}-conversation-key`}
              label={t('Derive conversation cache key')}
              description={t(
                'For matching Chat requests without a cache key, the server derives an isolated key from X-Conversation-Id only if the User-Agent contains WorkBuddy. Unless this conflicts with existing session metadata or header policies, the server uses the same key for both prompt_cache_key and Session-Id upstream so downstream services can route requests by session. The original ID is never forwarded. Cache hits are not guaranteed.'
              )}
              disabled={!eligible}
              checked={cache.derive_conversation_key ?? false}
              onCheckedChange={(checked) =>
                update({ derive_conversation_key: checked || undefined })
              }
            />
          </>
        )}
      </FieldSet>
      <Separator />
      <ChatCacheDiagnostics />
    </SettingsControlGroup>
  )
}
