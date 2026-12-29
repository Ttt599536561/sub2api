/**
 * User Subscription API
 * API for regular users to view their own subscriptions and progress
 */

import { apiClient } from './client'
import type { UserSubscription, SubscriptionProgress, DailyResetMutationResult } from '@/types'

export interface DailyResetRequest { expected_version: number; expected_date: string }
export interface AutoDailyResetRequest extends DailyResetRequest { enabled: boolean }

/**
 * Subscription summary for user dashboard
 */
export interface SubscriptionSummary {
  active_count: number
  total_used_usd: number
  subscriptions: Array<{
    id: number
    group_id: number
    group_name: string
    status: string
    daily_used_usd?: number
    daily_limit_usd?: number
    weekly_used_usd?: number
    weekly_limit_usd?: number
    monthly_used_usd?: number
    monthly_limit_usd?: number
    expires_at?: string
  }>
}

/**
 * Get list of current user's subscriptions
 */
export async function getMySubscriptions(): Promise<UserSubscription[]> {
  const response = await apiClient.get<UserSubscription[]>('/subscriptions')
  return response.data
}

/**
 * Get current user's active subscriptions
 */
export async function getActiveSubscriptions(): Promise<UserSubscription[]> {
  const response = await apiClient.get<UserSubscription[]>('/subscriptions/active')
  return response.data
}

export interface SubscriptionProgressInfo {
  subscription: UserSubscription
  progress: SubscriptionProgress
}

/** Get the active subscriptions and progress calculated from the same snapshot. */
export async function getSubscriptionsProgress(): Promise<SubscriptionProgressInfo[]> {
  const response = await apiClient.get<SubscriptionProgressInfo[]>('/subscriptions/progress')
  return response.data
}

/**
 * Get subscription summary for dashboard display
 */
export async function getSubscriptionSummary(): Promise<SubscriptionSummary> {
  const response = await apiClient.get<SubscriptionSummary>('/subscriptions/summary')
  return response.data
}

/**
 * Get progress for a specific subscription
 */
export async function getSubscriptionProgress(
  subscriptionId: number
): Promise<SubscriptionProgress> {
  const response = await apiClient.get<SubscriptionProgress>(
    `/subscriptions/${subscriptionId}/progress`
  )
  return response.data
}

export async function resetDailyQuota(
  subscriptionId: number,
  request: DailyResetRequest,
  operationId: string
): Promise<DailyResetMutationResult> {
  const response = await apiClient.post<DailyResetMutationResult>(
    `/subscriptions/${subscriptionId}/reset-daily`, request,
    { headers: { 'Idempotency-Key': operationId } }
  )
  return response.data
}

export async function setAutoDailyReset(
  subscriptionId: number,
  request: AutoDailyResetRequest,
  operationId: string
): Promise<DailyResetMutationResult> {
  const response = await apiClient.put<DailyResetMutationResult>(
    `/subscriptions/${subscriptionId}/auto-daily-reset`, request,
    { headers: { 'Idempotency-Key': operationId } }
  )
  return response.data
}

export async function getDailyResetState(subscriptionId: number): Promise<UserSubscription> {
  const response = await apiClient.get<UserSubscription>(`/subscriptions/${subscriptionId}/daily-reset-state`)
  return response.data
}

export async function getDailyResetOperation(subscriptionId: number, operationId: string): Promise<DailyResetMutationResult> {
  const response = await apiClient.get<DailyResetMutationResult>(
    `/subscriptions/${subscriptionId}/daily-reset-operations/${encodeURIComponent(operationId)}`
  )
  return response.data
}

export default {
  getMySubscriptions,
  getActiveSubscriptions,
  getSubscriptionsProgress,
  getSubscriptionSummary,
  getSubscriptionProgress,
  resetDailyQuota,
  setAutoDailyReset,
  getDailyResetState,
  getDailyResetOperation
}
