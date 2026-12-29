/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useTranslation } from 'react-i18next'

import { QuotaDetailsPopover } from '@/components/quota-details-popover'
import { Progress } from '@/components/ui/progress'
import { toIntlLocale } from '@/i18n/languages'
import { formatQuotaWithCurrency, getCurrencyDisplay } from '@/lib/currency'
import { cn } from '@/lib/utils'
import { useSystemConfigStore } from '@/stores/system-config-store'

import {
  API_KEY_STATUS,
  getQuotaWindowLabels,
  QUOTA_WINDOWS,
} from '../constants'
import type { ApiKey } from '../types'

type ApiKeyQuotaCellProps = {
  apiKey: ApiKey
  now: number
  variant?: 'table' | 'card'
}

export function ApiKeyQuotaCell(props: ApiKeyQuotaCellProps) {
  const { t, i18n } = useTranslation()
  useSystemConfigStore((state) => state.config.currency)
  const { meta: currency } = getCurrencyDisplay()
  const quotaUnit = currency.kind === 'tokens' ? t('Tokens') : currency.symbol
  const used = props.apiKey.used_quota
  const remaining = props.apiKey.remain_quota
  const total = used + remaining
  const hasProgress = !props.apiKey.unlimited_quota && total > 0
  const percentage = hasProgress
    ? Math.min(100, Math.max(0, (remaining / total) * 100))
    : 0
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const quotaFormat = { showSymbol: false, locale }
  const formattedUsed = formatQuotaWithCurrency(used, quotaFormat)
  const formattedRemaining = formatQuotaWithCurrency(remaining, quotaFormat)
  const formattedTotal = formatQuotaWithCurrency(total, quotaFormat)
  const formattedPercentage = new Intl.NumberFormat(locale, {
    maximumFractionDigits: 1,
  }).format(percentage)
  const windowLabels = getQuotaWindowLabels(t)
  const rollingFormat = {
    ...quotaFormat,
    abbreviate: false,
    digitsLarge: 6,
    digitsSmall: 6,
  }
  const windows = QUOTA_WINDOWS.flatMap((period) => {
    const limit = props.apiKey.quota_limits?.[period] ?? 0
    if (limit <= 0) return []
    const usage = props.apiKey.quota_usage?.[period] ?? 0
    const usedAmount = formatQuotaWithCurrency(usage, rollingFormat)
    const limitAmount = formatQuotaWithCurrency(limit, rollingFormat)
    const label = windowLabels[period]
    return [
      {
        period,
        label,
        value: `${usedAmount} / ${limitAmount}`,
        accessibleLabel: `${label}: ${t('Used')} ${usedAmount}; ${t('Limit')} ${limitAmount}`,
        exhausted: usage >= limit,
      },
    ]
  })
  const isInactive =
    props.apiKey.status !== API_KEY_STATUS.ENABLED ||
    remaining <= 0 ||
    (props.apiKey.expired_time !== -1 &&
      props.apiKey.expired_time * 1000 <= props.now)
  let progressColor = 'text-emerald-500'
  if (isInactive) progressColor = 'text-muted-foreground/60'
  else if (percentage <= 10) progressColor = 'text-rose-500'
  else if (percentage <= 30) progressColor = 'text-amber-500'
  const usageDescription = `${t('Used amount')} ${formattedUsed}`
  const remainingDescription = hasProgress
    ? `${t('Remaining')} ${formattedRemaining}; ${t('Remaining percentage')} ${formattedPercentage}%`
    : `${t('Remaining')} ${formattedRemaining}`
  const unlimitedLabel = windows.length ? t('No total limit') : t('Unlimited')
  const triggerLabel = [
    props.apiKey.unlimited_quota ? unlimitedLabel : remainingDescription,
    usageDescription,
    ...windows.map((entry) => entry.accessibleLabel),
  ].join('; ')

  const details = []
  if (!props.apiKey.unlimited_quota) {
    details.push({ label: t('Remaining'), value: formattedRemaining })
  }
  details.push({ label: t('Used amount'), value: formattedUsed })
  if (!props.apiKey.unlimited_quota) {
    details.push({ label: t('Current total quota'), value: formattedTotal })
  }
  if (hasProgress) {
    details.push({
      label: t('Remaining percentage'),
      value: `${formattedPercentage}%`,
    })
  }
  details.push(...windows)
  let description = t(
    'Total = used + remaining. It is not an initial allocation or a periodic budget; changing the remaining quota changes the total and percentage.'
  )
  if (props.apiKey.unlimited_quota) {
    description = windows.length
      ? t('Rolling limits still apply when the total quota is unlimited.')
      : t(
          'This API key has no quota limit. Requests still require available wallet or subscription quota.'
        )
  }
  if (windows.length) {
    const usageNote = t(
      'Rolling windows show used / limit. Usage includes reserved quota.'
    )
    description += ` ${usageNote}`
  }

  return (
    <QuotaDetailsPopover
      title={`${t('Quota')} (${quotaUnit})`}
      triggerLabel={
        props.variant === 'card'
          ? `${t('Quota')} (${quotaUnit}); ${triggerLabel}`
          : triggerLabel
      }
      details={details}
      description={description}
      className={cn(
        props.variant === 'card' ? 'space-y-2.5' : 'max-w-45 space-y-1.5',
        props.variant !== 'card' && windows.length > 0 && 'max-w-56'
      )}
      triggerClassName={props.variant === 'card' ? 'py-0' : undefined}
      afterTrigger={
        !props.apiKey.unlimited_quota && (
          <Progress
            value={percentage}
            aria-label={t('Remaining percentage')}
            className={cn(
              'w-full [&_[data-slot=progress-indicator]]:bg-current',
              progressColor
            )}
          />
        )
      }
    >
      <span
        data-slot='api-key-quota-values'
        className={cn(
          'grid w-full min-w-0 items-baseline gap-x-2 gap-y-1 text-sm',
          props.variant === 'card'
            ? 'grid-cols-[auto_minmax(0,1fr)]'
            : 'grid-cols-2'
        )}
      >
        {props.variant === 'card' && (
          <span className='text-muted-foreground'>
            {t('Remaining')}
            <span className='ml-1'>({quotaUnit})</span>
          </span>
        )}
        <span
          className={cn(
            'min-w-0 truncate',
            props.variant === 'card'
              ? 'text-right text-sm leading-5 font-normal'
              : 'text-left font-medium',
            !props.apiKey.unlimited_quota && 'tabular-nums',
            !props.apiKey.unlimited_quota &&
              remaining < 0 &&
              'text-destructive',
            remaining === 0 &&
              !props.apiKey.unlimited_quota &&
              'text-muted-foreground'
          )}
        >
          {props.apiKey.unlimited_quota ? unlimitedLabel : formattedRemaining}
        </span>
        {props.variant === 'card' && (
          <span className='text-muted-foreground'>{t('Used amount')}</span>
        )}
        <span
          className={cn(
            'text-muted-foreground min-w-0 truncate text-right tabular-nums',
            props.variant === 'card' && 'text-sm leading-5 font-normal'
          )}
        >
          {formattedUsed}
        </span>
        {windows.map((entry) => (
          <span
            key={entry.period}
            className='col-span-2 flex min-w-0 items-baseline justify-between gap-2 text-xs'
          >
            <span className='text-muted-foreground shrink-0'>
              {entry.label}
            </span>
            <span
              className={cn(
                'min-w-0 truncate tabular-nums',
                entry.exhausted && 'text-destructive'
              )}
            >
              {entry.value}
            </span>
          </span>
        ))}
      </span>
    </QuotaDetailsPopover>
  )
}
