import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import type { ModelSettings } from '../../types'
import { getModelsSectionContent } from '../section-registry'

const key = 'global.chat_completions_to_responses_policy'
const deriveLabel = 'Derive conversation cache key'
const policy = {
  enabled: true,
  all_channels: false,
  channel_ids: [3],
  model_patterns: ['^model-.*$'],
  future_field: { keep: true },
}
const empty = {
  requests: 0,
  input_tokens: 0,
  cached_tokens: 0,
  cache_write_tokens: 0,
  measured: 0,
  compared: 0,
  prefix_changed: 0,
  tools_changed: 0,
  settings_changed: 0,
  extended: 0,
  unchanged: 0,
  unpaired: 0,
  breakpoints: 0,
}
const stats = {
  window_minutes: 15,
  observe: {
    ...empty,
    keyed: 0,
    derived: 0,
    derived_measured: 0,
    derived_input_tokens: 0,
    derived_cached_tokens: 0,
  },
  preserve: {
    ...empty,
    requests: 8,
    keyed: 7,
    derived: 5,
    derived_measured: 3,
    derived_input_tokens: 8000,
    derived_cached_tokens: 3500,
    measured: 6,
    input_tokens: 40000,
    cached_tokens: 10000,
    cache_write_tokens: 12345,
    compared: 4,
    prefix_changed: 3,
    tools_changed: 2,
    settings_changed: 1,
  },
}

let client: QueryClient
let actions: HTMLDivElement

beforeEach(() => {
  client = new QueryClient()
  actions = document.createElement('div')
  document.body.append(actions)
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: stats },
  })
})

afterEach(async () => {
  cleanup()
  actions.remove()
  client.clear()
  await i18next.changeLanguage('en')
})

function renderSettings(value = JSON.stringify(policy)) {
  const settings = {
    [key]: value,
    'global.thinking_model_blacklist': '[]',
    'global.pass_through_request_enabled': false,
    'general_setting.ping_interval_enabled': false,
    'general_setting.ping_interval_seconds': 60,
  } as ModelSettings
  render(
    <QueryClientProvider client={client}>
      <SettingsPageProvider actionsContainer={actions}>
        {getModelsSectionContent('global', settings)}
      </SettingsPageProvider>
    </QueryClientProvider>
  )
  return screen.getByRole('textbox', {
    name: 'Policy JSON',
  }) as HTMLTextAreaElement
}

it('edits the latest JSON draft and saves only the existing policy option', async () => {
  const user = userEvent.setup()
  const editor = renderSettings()
  const draft = {
    ...policy,
    channel_ids: [3, 5],
    workbuddy_cache: {
      mode: 'observe',
      future_option: 42,
      developer_breakpoint: true,
      derive_conversation_key: true,
    },
  }
  fireEvent.input(editor, { target: { value: JSON.stringify(draft) } })
  expect(screen.getByRole('radio', { name: 'Observe' })).toBeChecked()
  const ua = screen.getByRole('textbox', { name: 'User-Agent contains' })
  expect(ua).toHaveValue('')
  await user.type(ua, 'Client-X')
  await user.click(screen.getByRole('radio', { name: 'Preserve' }))
  const breakpoint = screen.getByRole('switch', {
    name: 'Developer message breakpoint',
  })
  const derive = screen.getByRole('switch', { name: deriveLabel })
  expect(breakpoint).not.toBeChecked()
  expect(derive).not.toBeChecked()
  await user.click(breakpoint)
  await user.click(derive)
  expect(JSON.parse(editor.value)).toEqual({
    ...draft,
    workbuddy_cache: {
      mode: 'preserve',
      future_option: 42,
      user_agent_contains: 'Client-X',
      developer_breakpoint: true,
      derive_conversation_key: true,
    },
  })
  expect(api.put).not.toHaveBeenCalled()
  expect(api.get).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(api.put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
      key,
      value: editor.value,
    })
  )
})

it('keeps the ping toggle independent of the cache draft', async () => {
  const user = userEvent.setup()
  const editor = renderSettings()
  const interval = screen.getByRole('spinbutton', {
    name: 'Ping Interval (seconds)',
  })
  expect(interval).toBeDisabled()
  await user.click(screen.getByRole('switch', { name: 'Keep-alive Ping' }))
  expect(interval).toBeEnabled()
  expect(JSON.parse(editor.value)).toEqual(policy)
})

it('removes only the conversation key option when switched off', async () => {
  const user = userEvent.setup()
  const cache = {
    mode: 'preserve',
    developer_breakpoint: true,
    future_option: 42,
  }
  const editor = renderSettings(
    JSON.stringify({
      ...policy,
      workbuddy_cache: { ...cache, derive_conversation_key: true },
    })
  )
  const derive = screen.getByRole('switch', { name: deriveLabel })
  expect(derive).toBeChecked()
  expect(derive).toHaveAccessibleDescription(
    /X-Conversation-Id.*User-Agent.*WorkBuddy/
  )
  expect(derive).toHaveAccessibleDescription(/prompt_cache_key/)
  expect(derive).toHaveAccessibleDescription(/Session-Id/)
  derive.focus()
  await user.keyboard(' ')
  expect(derive).not.toBeChecked()
  expect(JSON.parse(editor.value)).toEqual({
    ...policy,
    workbuddy_cache: cache,
  })
})

it('defaults to off and clears both options when leaving preserve', async () => {
  const user = userEvent.setup()
  const editor = renderSettings()
  const off = screen.getByRole('radio', { name: 'Off' })
  expect(off).toBeChecked()
  expect(
    screen.queryByRole('switch', { name: deriveLabel })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('radio', { name: 'Preserve' }))
  const breakpoint = screen.getByRole('switch', {
    name: 'Developer message breakpoint',
  })
  const derive = screen.getByRole('switch', { name: deriveLabel })
  expect(derive).not.toBeChecked()
  await user.click(derive)
  expect(derive).toBeChecked()
  expect(breakpoint).not.toBeChecked()
  await user.click(breakpoint)
  expect(derive).toBeChecked()
  await user.click(screen.getByRole('radio', { name: 'Observe' }))
  expect(breakpoint).not.toBeInTheDocument()
  expect(derive).not.toBeInTheDocument()
  const ua = screen.getByRole('textbox', { name: 'User-Agent contains' })
  await user.type(ua, 'X')
  await user.clear(ua)
  expect(JSON.parse(editor.value)).toEqual({
    ...policy,
    workbuddy_cache: { mode: 'observe' },
  })
  await user.click(off)
  expect(JSON.parse(editor.value)).toEqual(policy)
})

it('disables key derivation when the policy scope is ineligible', () => {
  renderSettings(
    JSON.stringify({
      ...policy,
      all_channels: true,
      workbuddy_cache: { mode: 'preserve' },
    })
  )
  expect(screen.getByRole('switch', { name: deriveLabel })).toHaveAttribute(
    'aria-disabled',
    'true'
  )
})

it.each([
  { enabled: false },
  { all_channels: true },
  { channel_ids: [], channel_types: [1] },
  { model_patterns: [' '] },
])('prevents enabling cache with an ineligible scope: %j', (scope) => {
  const editor = renderSettings(JSON.stringify({ ...policy, ...scope }))
  for (const name of ['Observe', 'Preserve']) {
    expect(screen.getByRole('radio', { name })).toHaveAttribute(
      'aria-disabled',
      'true'
    )
  }
  expect(JSON.parse(editor.value)).toEqual({ ...policy, ...scope })
})

it('keeps malformed policy text on load and blocks saves until corrected', async () => {
  const editor = renderSettings('{"enabled":')
  expect(editor).toHaveValue('{"enabled":')
  await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
  expect(await screen.findByText('Invalid JSON format')).toBeVisible()
  expect(api.put).not.toHaveBeenCalled()
  for (const value of [
    '[]',
    '{"workbuddy_cache":null}',
    '{"workbuddy_cache":{"mode":"preserve","derive_conversation_key":"false"}}',
  ]) {
    fireEvent.input(editor, { target: { value } })
    expect(screen.getByText(/Fix the policy JSON/)).toBeVisible()
    expect(editor).toHaveValue(value)
  }
})

it('loads diagnostics only on manual refresh without saving the draft', async () => {
  client.setQueryData(['chat-cache-stats'], { ...stats, preserve: empty })
  let release!: () => void
  const pending = new Promise<void>((resolve) => {
    release = resolve
  })
  vi.mocked(api.get).mockImplementationOnce(async () => {
    await pending
    return { data: { success: true, data: stats } }
  })
  renderSettings()
  await userEvent.click(screen.getByRole('radio', { name: 'Observe' }))
  expect(api.get).not.toHaveBeenCalled()
  expect(screen.queryByRole('table')).not.toBeInTheDocument()
  const refresh = screen.getByRole('button', { name: 'Refresh' })
  refresh.focus()
  await userEvent.keyboard('{Enter}')
  await waitFor(() => expect(refresh).toBeDisabled())
  expect(screen.queryByRole('table')).not.toBeInTheDocument()
  release()
  const table = within(
    await screen.findByRole('table', { name: 'Anonymous cache diagnostics' })
  )
  expect(
    table.getByRole('row', { name: 'Metric Observe Preserve' })
  ).toBeVisible()
  expect(table.getByRole('row', { name: 'Requests 0 8' })).toBeVisible()
  expect(
    table.getByRole('row', { name: 'Requests with a cache key 0 7' })
  ).toBeVisible()
  expect(
    table.getByRole('row', { name: 'Requests with a derived key 0 5' })
  ).toBeVisible()
  expect(
    table.getByRole('row', { name: 'Measured samples with a derived key 0 3' })
  ).toBeVisible()
  expect(
    table.getByRole('row', {
      name: /Derived key cache read rate .*Not available 43\.75%/,
    })
  ).toBeVisible()
  expect(table.getByRole('row', { name: 'Measured samples 0 6' })).toBeVisible()
  expect(
    table.getByRole('row', { name: /Cache read rate .*Not available 25%/ })
  ).toBeVisible()
  expect(
    table.getByRole('row', { name: 'Cache write tokens 0 12,345' })
  ).toBeVisible()
  expect(api.get).toHaveBeenCalledExactlyOnceWith(
    '/api/option/chat_cache_stats'
  )
  expect(api.put).not.toHaveBeenCalled()
  expect(screen.getByRole('radio', { name: 'Observe' })).toBeChecked()
})

it.each([
  { cached: undefined, rate: 'Not available' },
  { cached: 0, rate: '0%' },
])(
  'keeps legacy counts visible and shows $rate for $cached cached tokens',
  async ({ cached, rate }) => {
    vi.mocked(api.get).mockResolvedValueOnce({
      data: {
        success: true,
        data: {
          ...stats,
          observe: empty,
          preserve: { ...stats.preserve, derived_cached_tokens: cached },
        },
      },
    })
    renderSettings()
    await userEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    const table = within(await screen.findByRole('table'))
    expect(
      table.getByRole('row', {
        name: 'Requests with a cache key Not available 7',
      })
    ).toBeVisible()
    expect(
      table.getByRole('row', {
        name: 'Requests with a derived key Not available 5',
      })
    ).toBeVisible()
    expect(
      table.getByRole('row', {
        name: `Derived key cache read rate (cached / input) Not available ${rate}`,
      })
    ).toBeVisible()
    expect(
      table.getByRole('row', { name: /Cache read rate .*Not available 25%/ })
    ).toBeVisible()
  }
)

it.each(['business', 'network', 'invalid counters', 'invalid derived tokens'])(
  'handles a diagnostics failure (%s) and waits for a manual retry',
  async (failure) => {
    if (failure === 'network') {
      vi.mocked(api.get).mockRejectedValueOnce(new Error('Unexpected payload'))
    } else {
      const invalid =
        failure === 'invalid derived tokens'
          ? { derived_input_tokens: 0.5 }
          : { measured: -1 }
      vi.mocked(api.get).mockResolvedValueOnce({
        data: {
          success: failure !== 'business',
          message: 'Unexpected payload',
          data:
            failure === 'business'
              ? stats
              : { ...stats, observe: { ...empty, ...invalid } },
        },
      })
    }
    renderSettings()
    const refresh = screen.getByRole('button', { name: 'Refresh' })
    await userEvent.click(refresh)
    expect(
      await screen.findByText('Failed to load cache diagnostics')
    ).toBeVisible()
    expect(screen.queryByText('Unexpected payload')).not.toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(api.get).toHaveBeenCalledTimes(1)
    await userEvent.click(refresh)
    expect(await screen.findByRole('table')).toBeVisible()
  }
)

it('reformats the same counters on language changes without another request', async () => {
  renderSettings()
  await userEvent.click(screen.getByRole('button', { name: 'Refresh' }))
  const table = within(await screen.findByRole('table'))
  for (const [language, expected] of [
    ['zhCN', '12,345'],
    ['zhTW', '12,345'],
    ['ja', '12,345'],
    ['vi', '12.345'],
    ['fr', '12 345'],
    ['ru', '12 345'],
    ['en', '12,345'],
    ['invalid_locale', new Intl.NumberFormat().format(12345)],
  ]) {
    await act(() => i18next.changeLanguage(language))
    expect(table.getByText(expected)).toBeVisible()
  }
  expect(api.get).toHaveBeenCalledTimes(1)
})
