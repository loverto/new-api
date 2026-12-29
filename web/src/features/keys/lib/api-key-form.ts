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
import type { TFunction } from 'i18next'
import { z } from 'zod'

import { formatQuotaWithCurrency, getCurrencyDisplay } from '@/lib/currency'
import {
  parseQuotaFromDollars,
  quotaUnitsToDollars,
  quotaUnitsToEditableAmount,
} from '@/lib/format'

import { DEFAULT_GROUP, QUOTA_WINDOWS } from '../constants'
import { apiKeySchema, type ApiKey, type ApiKeyFormData } from '../types'

// ============================================================================
// Form Schema
// ============================================================================

function quotaLimitInput(units = 0): string {
  if (!units) return ''
  const amount = quotaUnitsToEditableAmount(units)
  // A small active limit must never appear as zero (disabled).
  if (parseQuotaFromDollars(amount) === units) return String(amount)
  return String(quotaUnitsToDollars(units))
}

const decimalAmount = /^-?(?:\d+(?:\.\d*)?|\.\d+)$/

function quotaAmountError(
  input: string | number,
  t: TFunction
): string | undefined {
  const amount = Number(input)
  if (
    !Number.isFinite(amount) ||
    (typeof input === 'string' && !decimalAmount.test(input))
  ) {
    return t('Please enter a valid number')
  }
  if (amount < 0) return t('Quota must be zero or greater')
  const { config, meta } = getCurrencyDisplay()
  if (
    meta.kind === 'tokens' &&
    (!Number.isInteger(amount) || /\.\d*[1-9]/.test(String(input)))
  ) {
    return t('Enter a whole number')
  }

  const units = parseQuotaFromDollars(amount)
  // A tiny nonzero decimal can underflow even before conversion to quota units.
  if (units === 0 && /[1-9]/.test(String(input))) {
    return t('This amount rounds to zero. Enter a larger amount.')
  }
  // Match maxTokenQuota and the wallet's safe integer bound.
  const max = Math.min(
    Number.MAX_SAFE_INTEGER,
    Math.round(1_000_000_000 * config.quotaPerUnit)
  )
  if (!Number.isSafeInteger(units) || units > max) {
    return t('Quota value exceeds valid range, maximum is {{max}}', {
      max: formatQuotaWithCurrency(max, { abbreviate: false }),
    })
  }
}

export function getApiKeyFormSchema(t: TFunction, maxAutoGroups = 5) {
  const autoGroupLimit =
    Number.isInteger(maxAutoGroups) && maxAutoGroups > 0 ? maxAutoGroups : 5

  return z
    .object({
      // RHF reset publishes the target and its defaults together. Never sent to the API.
      loaded_key_id: z.number().optional(),
      name: z.string().min(1, t('Please enter a name')),
      remain_quota_dollars: z.number().optional(),
      quota_limit_amounts: z.record(z.enum(QUOTA_WINDOWS), z.string().trim()),
      original_quota: apiKeySchema
        .pick({ remain_quota: true, quota_limits: true })
        .optional(),
      expired_time: z.date().nullable(),
      unlimited_quota: z.boolean(),
      model_limits: z.array(z.string()),
      allow_ips: z.string().optional(),
      allow_user_quota_query: z.boolean(),
      group: z.string().optional(),
      auto_groups_mode: z.enum(['inherit', 'custom']),
      auto_groups: z.array(z.string()),
      cross_group_retry: z.boolean().optional(),
      tokenCount: z.number().min(1).optional(),
    })
    .superRefine((data, ctx) => {
      if (data.group === 'auto') {
        if (
          data.auto_groups_mode === 'custom' &&
          data.auto_groups.length === 0
        ) {
          ctx.addIssue({
            code: 'custom',
            path: ['auto_groups'],
            message: t(
              'Select at least one Auto group or restore global Auto.'
            ),
          })
        }

        if (data.auto_groups.length > autoGroupLimit) {
          ctx.addIssue({
            code: 'custom',
            path: ['auto_groups'],
            message: t('Select at most {{max}} Auto groups', {
              max: autoGroupLimit,
            }),
          })
        }

        if (new Set(data.auto_groups).size !== data.auto_groups.length) {
          ctx.addIssue({
            code: 'custom',
            path: ['auto_groups'],
            message: t('Auto groups must not contain duplicates'),
          })
        }
      }

      for (const period of QUOTA_WINDOWS) {
        const input = data.quota_limit_amounts[period]
        const stored = data.original_quota?.quota_limits?.[period]
        if (!input || input === quotaLimitInput(stored)) continue
        const message = quotaAmountError(input, t)
        if (message) {
          ctx.addIssue({
            code: 'custom',
            path: ['quota_limit_amounts', period],
            message,
          })
        }
      }

      if (data.unlimited_quota) return
      const original = data.original_quota?.remain_quota
      if (
        original !== undefined &&
        original >= 0 &&
        data.remain_quota_dollars === quotaUnitsToDollars(original)
      ) {
        return
      }
      const message =
        data.remain_quota_dollars === undefined
          ? t('Quota must be zero or greater')
          : quotaAmountError(data.remain_quota_dollars, t)
      if (message) {
        ctx.addIssue({
          code: 'custom',
          path: ['remain_quota_dollars'],
          message,
        })
      }
    })
}

export type ApiKeyFormValues = z.infer<ReturnType<typeof getApiKeyFormSchema>>

// ============================================================================
// Form Defaults
// ============================================================================

export const API_KEY_FORM_DEFAULT_VALUES: ApiKeyFormValues = {
  name: '',
  remain_quota_dollars: 10,
  quota_limit_amounts: { '5h': '', '24h': '', '7d': '', '30d': '' },
  expired_time: null,
  unlimited_quota: true,
  model_limits: [],
  allow_ips: '',
  allow_user_quota_query: true,
  group: DEFAULT_GROUP,
  auto_groups_mode: 'inherit',
  auto_groups: [],
  cross_group_retry: true,
  tokenCount: 1,
}

export function getApiKeyFormDefaultValues(
  defaultUseAutoGroup: boolean
): ApiKeyFormValues {
  return {
    ...API_KEY_FORM_DEFAULT_VALUES,
    quota_limit_amounts: { ...API_KEY_FORM_DEFAULT_VALUES.quota_limit_amounts },
    group: defaultUseAutoGroup ? 'auto' : DEFAULT_GROUP,
    auto_groups_mode: 'inherit',
    auto_groups: [],
    cross_group_retry: defaultUseAutoGroup,
  }
}

// ============================================================================
// Form Data Transformation
// ============================================================================

/**
 * Transform form data to API payload
 */
export function transformFormDataToPayload(
  data: ApiKeyFormValues
): ApiKeyFormData {
  // The API replaces the entire object. Keep untouched integers verbatim,
  // including when the display currency cannot round-trip them exactly.
  const limits = { '5h': 0, '24h': 0, '7d': 0, '30d': 0 }
  let limitsChanged = false
  for (const period of QUOTA_WINDOWS) {
    const stored = data.original_quota?.quota_limits?.[period] ?? 0
    const input = data.quota_limit_amounts[period]
    limits[period] =
      input === quotaLimitInput(stored)
        ? stored
        : parseQuotaFromDollars(Number(input))
    if (limits[period] !== stored) limitsChanged = true
  }

  const original = data.original_quota?.remain_quota
  const amount = data.remain_quota_dollars ?? 0
  const remaining =
    original !== undefined && amount === quotaUnitsToDollars(original)
      ? original
      : parseQuotaFromDollars(amount)
  return {
    name: data.name,
    remain_quota: data.unlimited_quota ? 0 : remaining,
    ...(limitsChanged && { quota_limits: limits }),
    expired_time: data.expired_time
      ? Math.floor(data.expired_time.getTime() / 1000)
      : -1,
    unlimited_quota: data.unlimited_quota,
    model_limits_enabled: data.model_limits.length > 0,
    model_limits: data.model_limits.join(','),
    allow_ips: data.allow_ips || '',
    allow_user_quota_query: data.allow_user_quota_query,
    group: data.group || '',
    auto_groups:
      data.group === 'auto' && data.auto_groups_mode === 'custom'
        ? data.auto_groups
        : [],
    cross_group_retry: data.group === 'auto' ? !!data.cross_group_retry : false,
  }
}

/**
 * Transform API key data to form defaults
 */
export function transformApiKeyToFormDefaults(
  apiKey: ApiKey,
  availableAutoGroups: string[] = [],
  maxAutoGroups = 5
): ApiKeyFormValues {
  const availableSet = new Set(availableAutoGroups)
  const storedAutoGroups = apiKey.auto_groups ?? []
  const autoGroups = storedAutoGroups
    .filter((group) => availableSet.has(group))
    .slice(0, Math.max(0, maxAutoGroups))
  const autoGroupsMode = storedAutoGroups.length > 0 ? 'custom' : 'inherit'
  const amounts = { ...API_KEY_FORM_DEFAULT_VALUES.quota_limit_amounts }
  for (const period of QUOTA_WINDOWS) {
    amounts[period] = quotaLimitInput(apiKey.quota_limits?.[period])
  }

  return {
    name: apiKey.name,
    remain_quota_dollars: apiKey.unlimited_quota
      ? 0
      : quotaUnitsToDollars(apiKey.remain_quota),
    quota_limit_amounts: amounts,
    original_quota: {
      remain_quota: apiKey.remain_quota,
      quota_limits: apiKey.quota_limits,
    },
    expired_time:
      apiKey.expired_time > 0 ? new Date(apiKey.expired_time * 1000) : null,
    unlimited_quota: apiKey.unlimited_quota,
    model_limits: apiKey.model_limits
      ? apiKey.model_limits.split(',').filter(Boolean)
      : [],
    allow_ips: apiKey.allow_ips || '',
    allow_user_quota_query: !!apiKey.allow_user_quota_query,
    group: apiKey.group || DEFAULT_GROUP,
    auto_groups_mode: autoGroupsMode,
    auto_groups: autoGroups,
    cross_group_retry: !!apiKey.cross_group_retry,
    tokenCount: 1,
  }
}
