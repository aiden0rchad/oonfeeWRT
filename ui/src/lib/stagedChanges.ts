/**
 * Desired-state writes, announced.
 *
 * Every successful write to the site model or the policy (a network, a WLAN, a
 * mesh, an uplink, a group, a zone, a rule, a per-device override, a client
 * policy) calls `notifyStaged`. The apply flow listens: it throws away the
 * preview and every acknowledgement earned against it (a plan computed before
 * an edit must never sit beside an enabled Apply) and the apply bar appears.
 *
 * Kept out of `api.ts` so the isolated demo, which replaces that module, still
 * builds against the same listener set.
 */
export const stagedListeners = new Set<() => void>()

export function notifyStaged() {
  stagedListeners.forEach((listener) => listener())
}

/**
 * Writes that change the fleet or the plan without being a desired-state edit
 * (adopt, un-adopt, restore, a capability change): any preview held was computed
 * for a fleet that is no longer true, so it and its acknowledgements go, but
 * nothing is "staged".
 */
export const invalidatedListeners = new Set<() => void>()

export function notifyInvalidated() {
  invalidatedListeners.forEach((listener) => listener())
}
