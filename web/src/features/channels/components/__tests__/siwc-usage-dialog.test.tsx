import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Row } from '@tanstack/react-table'
import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useEffect } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { api } from '@/lib/api'
import { formatQuotaWithCurrency } from '@/lib/currency'
import { formatTimestampToDate } from '@/lib/format'

import type { SIWCUsage } from '../../api'
import { CHANNEL_TYPE_SIWC } from '../../constants'
import { channelSchema, type Channel } from '../../types'
import { BalanceCell } from '../channels-columns'
import { ChannelsProvider, useChannels } from '../channels-provider'
import { DataTableRowActions } from '../data-table-row-actions'
import { BalanceQueryDialog } from '../dialogs/balance-query-dialog'
import { CodexUsageDialog } from '../dialogs/codex-usage-dialog'

let client: QueryClient
const usage = {
  status: 'refresh_pending',
  email: 'sample-account',
  plan_type: 'plus',
  used_quota: 1_250_000,
  expires_at: 1_700_000_000,
  observed_at: 1_700_001_000,
  five_hour: { remaining_percent: 73, reset_at: 1_700_002_000 },
  weekly: { remaining_percent: 0, reset_at: 1_700_003_000 },
  credits: { balance: 18.25, unlimited: false, has_credits: true },
} satisfies SIWCUsage

function response(data: SIWCUsage) {
  return { data: { success: true, data } }
}

function ChannelView(props: {
  channel: Channel
  visible: boolean
  showActions: boolean
}) {
  const { channel, visible, showActions } = props
  const { open, setOpen, setCurrentRow, setSensitiveVisible } = useChannels()
  useEffect(() => {
    setSensitiveVisible(visible)
    if (!showActions) {
      setCurrentRow(channel)
      setOpen('balance-query')
    }
  }, [
    channel,
    showActions,
    visible,
    setCurrentRow,
    setOpen,
    setSensitiveVisible,
  ])
  return (
    <>
      {showActions && (
        <TooltipProvider>
          <BalanceCell channel={channel} />
          <DataTableRowActions row={{ original: channel } as Row<Channel>} />
        </TooltipProvider>
      )}
      <BalanceQueryDialog
        open={open === 'balance-query'}
        onOpenChange={(next) => !next && setOpen(null)}
      />
    </>
  )
}

function panel({ id = 41, visible = true, showActions = false } = {}) {
  const channel = channelSchema.parse({
    id,
    type: CHANNEL_TYPE_SIWC,
    name: `Channel ${id}`,
    key: '',
    status: 1,
    created_time: 1,
    test_time: 0,
    response_time: 0,
    balance_updated_time: 0,
  })
  return (
    <QueryClientProvider client={client}>
      <ChannelsProvider>
        <ChannelView
          channel={channel}
          visible={visible}
          showActions={showActions}
        />
      </ChannelsProvider>
    </QueryClientProvider>
  )
}

beforeEach(() => {
  client = new QueryClient()
  vi.spyOn(api, 'get').mockResolvedValue(response(usage))
  vi.spyOn(api, 'post').mockRejectedValue(new Error('Unexpected POST'))
})

afterEach(() => {
  cleanup()
  client.clear()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

test.each(['badge', 'menu'])(
  'the SIWC account %s opens the same read-only dialog',
  async (entry) => {
    const user = userEvent.setup()
    render(panel({ showActions: true }))
    expect(api.get).not.toHaveBeenCalled()
    if (entry === 'menu') {
      await user.click(screen.getByRole('button', { name: 'Open menu' }))
      await user.click(
        await screen.findByRole('menuitem', { name: 'Account Info' })
      )
    } else {
      const badge = screen.getByRole('button', { name: 'Account Info' })
      expect(badge).toHaveAttribute('aria-haspopup', 'dialog')
      await user.click(badge)
    }

    const dialog = within(
      await screen.findByRole('dialog', { name: 'SIWC Account & Usage' })
    )
    expect(await dialog.findByText('Channel 41 (#41)')).toBeInTheDocument()
    expect(dialog.queryByText('Update Balance')).not.toBeInTheDocument()
    expect(dialog.queryByText('Reset Credits')).not.toBeInTheDocument()
    expect(dialog.queryByText('Raw JSON')).not.toBeInTheDocument()
    const link = dialog.getByRole('link', { name: 'View usage in ChatGPT' })
    expect(link).toHaveAttribute('href', 'https://chatgpt.com/settings/usage')
    expect(link).toHaveAttribute('rel', 'noreferrer')
    expect(api.get).toHaveBeenCalledTimes(1)
    expect(api.get).toHaveBeenCalledWith('/api/channel/41/siwc/usage', {
      signal: expect.anything(),
      disableDuplicate: true,
      skipBusinessError: true,
      skipErrorHandler: true,
    })
    expect(api.post).not.toHaveBeenCalled()
  }
)

test('distinguishes authorization, access expiry, local quota and reported usage', async () => {
  render(panel())
  expect(await screen.findByText(usage.email)).toBeInTheDocument()
  expect(screen.getByText('Plus')).toBeInTheDocument()
  expect(screen.getByText('ChatGPT account authorized')).toBeInTheDocument()
  expect(screen.getByText('Access token refresh pending')).toBeInTheDocument()
  expect(screen.getByText('Access token expires at')).toBeInTheDocument()
  expect(
    screen.getByText(`${formatTimestampToDate(usage.expires_at)} (Expired)`)
  ).toBeInTheDocument()
  expect(screen.getByText('Local channel usage (New API)')).toBeInTheDocument()
  const local = formatQuotaWithCurrency(usage.used_quota, { abbreviate: false })
  expect(screen.getByText(local)).toBeInTheDocument()

  const report = within(
    screen.getByRole('region', { name: 'Last reported upstream usage' })
  )
  expect(report.queryByText(local)).not.toBeInTheDocument()
  expect(report.getByText('Credit balance')).toBeInTheDocument()
  expect(report.getByText('18.25')).toBeInTheDocument()
  expect(report.getByText('Credits available')).toBeInTheDocument()
  for (const timestamp of [
    usage.observed_at,
    usage.five_hour.reset_at,
    usage.weekly.reset_at,
  ]) {
    expect(
      report.getByText(formatTimestampToDate(timestamp))
    ).toBeInTheDocument()
  }
  expect(
    report.getByRole('progressbar', { name: '5-Hour Window Remaining: 73%' })
  ).toHaveAttribute('aria-valuenow', '73')
  expect(
    report.getByRole('progressbar', { name: 'Weekly Window Remaining: 0%' })
  ).toHaveAttribute('aria-valuenow', '0')
})

test.each([
  ['not_connected', 'Not connected'],
  ['reauthorize', 'Reauthorization required'],
  ['authorized', 'ChatGPT account authorized'],
] as const)(
  'missing upstream data stays unavailable for %s',
  async (status, label) => {
    vi.mocked(api.get).mockResolvedValue(response({ status, used_quota: 0 }))
    render(panel())
    expect(await screen.findByText(label)).toBeInTheDocument()
    expect(screen.getByText('Plan: Unknown')).toBeInTheDocument()
    expect(screen.getByText(formatQuotaWithCurrency(0))).toBeInTheDocument()
    const report = screen.getByRole('region', {
      name: 'Last reported upstream usage',
    })
    expect(report).toHaveTextContent('Unavailable')
    expect(report).toHaveTextContent('Check ChatGPT for current usage.')
    expect(report).not.toHaveTextContent('0%')
    expect(report).not.toHaveTextContent('No credits available')
    expect(within(report).queryByRole('progressbar')).not.toBeInTheDocument()
  }
)

test('refresh only rereads SIWC data on demand and replaces a partial report', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const storage = vi.spyOn(Storage.prototype, 'setItem')
  const get = vi.mocked(api.get).mockResolvedValueOnce(
    response({
      status: 'authorized',
      used_quota: 10,
      weekly: { remaining_percent: 25 },
      credits: { unlimited: true, has_credits: true },
    })
  )
  const user = userEvent.setup()
  render(panel())
  expect(await screen.findByText('Unlimited')).toBeInTheDocument()
  expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '25')
  expect(screen.queryByText('0%')).not.toBeInTheDocument()
  await act(async () => {
    await vi.advanceTimersByTimeAsync(60_000)
    await client.invalidateQueries({ queryKey: ['channels'] })
  })
  expect(get).toHaveBeenCalledTimes(1)
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(await screen.findByText('18.25')).toBeInTheDocument()
  expect(screen.queryByText('Unlimited')).not.toBeInTheDocument()
  expect(get.mock.calls.map(([url]) => url)).toEqual([
    '/api/channel/41/siwc/usage',
    '/api/channel/41/siwc/usage',
  ])
  expect(api.post).not.toHaveBeenCalled()
  expect(storage.mock.contexts).not.toContain(sessionStorage)
})

test('hiding sensitive data masks the cell, disables the menu and suppresses even a directly opened query', async () => {
  const user = userEvent.setup()
  const view = render(panel({ visible: false, showActions: true }))
  expect(screen.getAllByText('••••')).toHaveLength(2)
  expect(screen.queryByText('Account Info')).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Open menu' }))
  expect(
    await screen.findByRole('menuitem', { name: 'Account Info' })
  ).toHaveAttribute('aria-disabled', 'true')
  view.rerender(panel({ visible: false }))
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  expect(api.get).not.toHaveBeenCalled()
})

test('switching rows aborts refresh, discards a late result and clears details when hidden', async () => {
  const user = userEvent.setup()
  const view = render(panel())
  await screen.findByText(usage.email)
  let finish!: (result: ReturnType<typeof response>) => void
  const pending = new Promise<ReturnType<typeof response>>((resolve) => {
    finish = resolve
  })
  const get = vi
    .mocked(api.get)
    .mockImplementationOnce(() => pending)
    .mockResolvedValueOnce(
      response({
        status: 'authorized',
        email: 'second-account',
        used_quota: 0,
        credits: { unlimited: false, has_credits: false, balance: 0 },
      })
    )
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  await waitFor(() => expect(get).toHaveBeenCalledTimes(2))
  const signal = get.mock.calls[1]?.[1]?.signal
  view.rerender(panel({ id: 42 }))
  expect(signal?.aborted).toBe(true)
  expect(screen.queryByText(usage.email)).not.toBeInTheDocument()
  expect(await screen.findByText('second-account')).toBeInTheDocument()
  await act(async () => {
    finish(response(usage))
    await pending
  })
  expect(screen.getByText('No credits available')).toBeInTheDocument()
  expect(screen.getByText('0')).toBeInTheDocument()
  expect(screen.queryByText(usage.email)).not.toBeInTheDocument()
  expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
  view.rerender(panel({ id: 42, visible: false }))
  expect(screen.queryByText('second-account')).not.toBeInTheDocument()
  expect(get).toHaveBeenCalledTimes(3)
})

test('a failed read offers manual retry without showing raw server details', async () => {
  vi.mocked(api.get).mockResolvedValueOnce({
    data: { success: false, message: 'internal detail', data: usage },
  })
  const user = userEvent.setup()
  render(panel())
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Failed to fetch usage'
  )
  expect(screen.queryByText('internal detail')).not.toBeInTheDocument()
  expect(screen.queryByText(usage.email)).not.toBeInTheDocument()
  expect(api.get).toHaveBeenCalledTimes(1)
  await user.click(screen.getByRole('button', { name: 'Refresh' }))
  expect(await screen.findByText(usage.email)).toBeInTheDocument()
})

test('the shared Codex cards still show used percentages and reset timing', async () => {
  render(
    <CodexUsageDialog
      open
      onOpenChange={vi.fn()}
      response={{
        success: true,
        data: {
          plan_type: 'pro',
          rate_limit: {
            primary_window: {
              used_percent: 81,
              limit_window_seconds: 18_000,
              reset_after_seconds: 120,
            },
          },
        },
      }}
    />
  )
  expect(await screen.findByText('Pro')).toBeInTheDocument()
  expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '81')
  expect(screen.getByText('2m 0s')).toBeInTheDocument()
  expect(screen.getByText('Reset Credits')).toBeInTheDocument()
  expect(api.get).not.toHaveBeenCalled()
})
