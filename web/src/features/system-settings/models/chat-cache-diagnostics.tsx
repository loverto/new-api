import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { StaticDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { Button } from '@/components/ui/button'
import { FieldDescription } from '@/components/ui/field'
import { Spinner } from '@/components/ui/spinner'
import { toIntlLocale } from '@/i18n/languages'
import { api } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import { requireServerSuccess } from '@/lib/server-error-message'

const count = z.int().nonnegative()
const counters = z.object({
  requests: count.optional(),
  keyed: count.optional(),
  derived: count.optional(),
  derived_measured: count.optional(),
  derived_input_tokens: count.optional(),
  derived_cached_tokens: count.optional(),
  measured: count,
  input_tokens: count,
  cached_tokens: count,
  cache_write_tokens: count,
  compared: count,
  prefix_changed: count,
  tools_changed: count,
  settings_changed: count,
})
const statsResponse = z.object({
  success: z.literal(true),
  data: z.object({
    window_minutes: z.int().positive(),
    observe: counters,
    preserve: counters,
  }),
})
type Counters = z.infer<typeof counters>
type Metric = {
  key: keyof Counters | 'readRate' | 'derivedReadRate'
  label: string
}

export function ChatCacheDiagnostics() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const query = useQuery({
    queryKey: ['chat-cache-stats'],
    enabled: false,
    networkMode: 'always',
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
    queryFn: async () => {
      const response = await api.get<unknown>('/api/option/chat_cache_stats')
      return statsResponse.parse(requireServerSuccess(response.data)).data
    },
  })
  const stats = query.isFetchedAfterMount ? query.data : undefined

  function display(metric: Metric, values: Counters): string {
    if (metric.key !== 'readRate' && metric.key !== 'derivedReadRate') {
      const value = values[metric.key]
      if (value === undefined) return t('Not available')
      return formatNumber(value, locale)
    }
    const derived = metric.key === 'derivedReadRate'
    const input = derived ? values.derived_input_tokens : values.input_tokens
    const cached = derived ? values.derived_cached_tokens : values.cached_tokens
    if (!input || cached === undefined) return t('Not available')
    return new Intl.NumberFormat(locale, {
      style: 'percent',
      maximumFractionDigits: 2,
    }).format(cached / input)
  }

  return (
    <>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <h4 className='text-sm font-medium'>
          {t('Anonymous cache diagnostics')}
        </h4>
        <Button
          type='button'
          variant='outline'
          size='sm'
          disabled={query.isFetching}
          onClick={() => void query.refetch()}
        >
          {query.isFetching && <Spinner data-icon='inline-start' aria-hidden />}
          {query.isFetching ? t('Refreshing...') : t('Refresh')}
        </Button>
      </div>
      <FieldDescription>
        {t(
          'Last {{minutes}} minutes on this node. Requests are paired for comparison by structure only and may belong to different sessions.',
          { minutes: formatNumber(stats?.window_minutes ?? 15, locale) }
        )}
      </FieldDescription>
      {query.isFetchedAfterMount && query.isError && (
        <ErrorState
          className='min-h-0'
          title={t('Failed to load cache diagnostics')}
        />
      )}
      {stats && !query.isError && (
        <>
          <FieldDescription>
            {t(
              'Requests with a cache key include those with existing or derived keys. Requests with a derived key are counted when the upstream call completes successfully, regardless of billing.'
            )}
          </FieldDescription>
          <StaticDataTable<Metric>
            tableProps={{ 'aria-label': t('Anonymous cache diagnostics') }}
            getRowKey={(metric) => metric.key}
            data={[
              { key: 'requests', label: t('Requests') },
              { key: 'keyed', label: t('Requests with a cache key') },
              { key: 'measured', label: t('Measured samples') },
              { key: 'readRate', label: t('Cache read rate (cached / input)') },
              { key: 'cache_write_tokens', label: t('Cache write tokens') },
              { key: 'derived', label: t('Requests with a derived key') },
              {
                key: 'derived_measured',
                label: t('Measured samples with a derived key'),
              },
              {
                key: 'derivedReadRate',
                label: t('Derived key cache read rate (cached / input)'),
              },
              { key: 'compared', label: t('Structural comparisons') },
              {
                key: 'prefix_changed',
                label: t('Prefix changes (system or conversation)'),
              },
              { key: 'tools_changed', label: t('Tool changes') },
              { key: 'settings_changed', label: t('Settings changes') },
            ]}
            columns={[
              { id: 'metric', header: t('Metric'), cell: (row) => row.label },
              {
                id: 'observe',
                header: t('Observe'),
                cell: (row) => display(row, stats.observe),
              },
              {
                id: 'preserve',
                header: t('Preserve'),
                cell: (row) => display(row, stats.preserve),
              },
            ]}
          />
        </>
      )}
    </>
  )
}
