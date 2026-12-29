import { useQuery } from '@tanstack/react-query'
import { ExternalLink } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { formatQuotaWithCurrency, getCurrencyLabel } from '@/lib/currency'
import { formatTimestampToDate } from '@/lib/format'

import { getSIWCUsage, type SIWCUsage } from '../../api'
import {
  AccountStatusCard,
  AccountTypeBadge,
  InfoField,
  SectionHeading,
  UsageWindowCard,
} from './codex-usage-dialog'

function AuthorizationBadges({ status }: { status: SIWCUsage['status'] }) {
  const { t } = useTranslation()
  switch (status) {
    case 'not_connected':
      return (
        <StatusBadge
          label={t('Not connected')}
          variant='neutral'
          copyable={false}
        />
      )
    case 'reauthorize':
      return (
        <StatusBadge
          label={t('Reauthorization required')}
          variant='danger'
          copyable={false}
        />
      )
    case 'authorized':
    case 'refresh_pending':
      return (
        <>
          <StatusBadge
            label={t('ChatGPT account authorized')}
            variant='success'
            copyable={false}
          />
          {status === 'refresh_pending' && (
            <StatusBadge
              label={t('Access token refresh pending')}
              variant='warning'
              copyable={false}
            />
          )}
        </>
      )
  }
}

function ReportedUsage({ usage }: { usage: SIWCUsage }) {
  const { t } = useTranslation()
  const { observed_at, five_hour, weekly, credits } = usage
  const title = t('Last reported upstream usage')

  return (
    <section aria-label={title} className='flex flex-col gap-3'>
      <SectionHeading
        title={title}
        description={
          observed_at ? formatTimestampToDate(observed_at) : undefined
        }
      />
      {!five_hour && !weekly && !credits && (
        <p className='text-muted-foreground text-sm'>
          {t('SIWC has not reported limits. Check ChatGPT for current usage.')}
        </p>
      )}
      <div className='grid grid-cols-1 gap-3 md:grid-cols-2'>
        <UsageWindowCard
          title={t('5-Hour Window')}
          remaining
          percent={five_hour?.remaining_percent}
          resetAt={five_hour?.reset_at}
        />
        <UsageWindowCard
          title={t('Weekly Window')}
          remaining
          percent={weekly?.remaining_percent}
          resetAt={weekly?.reset_at}
        />
      </div>
      <div className='bg-muted/40 flex flex-wrap items-center gap-2 rounded-xl p-3 text-sm'>
        <span className='text-muted-foreground'>{t('Credit balance')}</span>
        <span className='font-semibold tabular-nums'>
          {credits?.unlimited
            ? t('Unlimited')
            : (credits?.balance ?? t('Unavailable'))}
        </span>
        {credits && !credits.unlimited && (
          <StatusBadge
            label={
              credits.has_credits
                ? t('Credits available')
                : t('No credits available')
            }
            variant={credits.has_credits ? 'success' : 'neutral'}
            copyable={false}
          />
        )}
      </div>
    </section>
  )
}

// Only mounted for an open, visible SIWC row. Closing or switching rows
// cancels the read, and channel list refreshes do not invalidate this query.
export function SIWCUsageDialog(props: {
  channelId: number
  channelName: string
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const query = useQuery({
    queryKey: ['siwc-usage', props.channelId],
    queryFn: ({ signal }) => getSIWCUsage(props.channelId, signal),
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchInterval: false,
    meta: { errorToast: false },
  })
  const usage = query.isError ? undefined : query.data
  const expiresAt = usage?.expires_at
  let accessExpiry = t('Unavailable')
  if (expiresAt && expiresAt > 0) {
    accessExpiry = formatTimestampToDate(expiresAt)
    if (expiresAt * 1000 <= query.dataUpdatedAt) {
      accessExpiry += ` (${t('Expired')})`
    }
  }
  const localUsage = formatQuotaWithCurrency(usage?.used_quota, {
    abbreviate: false,
  })

  return (
    <Dialog
      open
      onOpenChange={props.onOpenChange}
      title={t('SIWC Account & Usage')}
      description={t('Refresh only reloads saved account and usage data.')}
      contentClassName='sm:max-w-[900px]'
      bodyClassName='flex flex-col gap-4'
      footer={
        <>
          <a
            href='https://chatgpt.com/settings/usage'
            target='_blank'
            rel='noreferrer'
            className='text-primary inline-flex items-center gap-1 text-sm hover:underline sm:mr-auto'
          >
            {t('View usage in ChatGPT')}
            <ExternalLink className='size-4' />
          </a>
          <Button
            type='button'
            variant='outline'
            onClick={() => props.onOpenChange(false)}
          >
            {t('Close')}
          </Button>
        </>
      }
    >
      <AccountStatusCard
        title={t('SIWC Account Status')}
        onRefresh={() => void query.refetch()}
        isRefreshing={query.isFetching}
        badges={
          usage && (
            <>
              {usage.plan_type ? (
                <AccountTypeBadge planType={usage.plan_type} />
              ) : (
                <StatusBadge
                  label={`${t('Plan')}: ${t('Unknown')}`}
                  variant='neutral'
                  copyable={false}
                />
              )}
              <AuthorizationBadges status={usage.status} />
            </>
          )
        }
      >
        {query.isPending && <LoadingState className='md:col-span-2' />}
        {query.isError && (
          <Alert variant='destructive' className='md:col-span-2'>
            <AlertDescription>{t('Failed to fetch usage')}</AlertDescription>
          </Alert>
        )}
        {usage && (
          <>
            <InfoField
              label={t('Email')}
              value={usage.email || t('Unavailable')}
              copyable={Boolean(usage.email)}
            />
            <InfoField
              label={t('Channel')}
              value={`${props.channelName} (#${props.channelId})`}
              copyable={false}
            />
            <InfoField
              label={t('Access token expires at')}
              value={accessExpiry}
              copyable={false}
            />
            <InfoField
              label={t('Local channel usage (New API)')}
              value={
                getCurrencyLabel() === 'Tokens'
                  ? `${localUsage} Tokens`
                  : localUsage
              }
              copyable={false}
            />
          </>
        )}
      </AccountStatusCard>
      {usage && <ReportedUsage usage={usage} />}
    </Dialog>
  )
}
