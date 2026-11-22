import type { BrowserSubscription, PushSupport } from '../lib/push'

/** The synthetic preview has no controller to push from: it never touches the service worker, push or notifications. */
const unavailable = () => Promise.reject(new Error('Push notifications are not available in the demo.'))

export const pushSupport = (): PushSupport => 'demo'
export const notificationPermission = (): NotificationPermission => 'default'
export const requestPermission = (): Promise<NotificationPermission> => unavailable()
export const endpointID = (): Promise<string> => unavailable()
export const currentSubscription = (): Promise<BrowserSubscription | null> => Promise.resolve(null)
export const subscribeBrowser = (): Promise<BrowserSubscription> => unavailable()
export const unsubscribeBrowser = (): Promise<void> => unavailable()
export const browserName = () => 'Demo browser'
export class SubscriptionChanged extends Error {}
export const exclusive = <T,>(task: () => Promise<T>): Promise<T> => task()
