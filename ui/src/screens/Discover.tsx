import { useEffect, useState } from 'react'
import { api, ApiError } from '../lib/api'
import type { Discovered, ScanPlan, ScanResult } from '../lib/api'
import { Button, Banner } from '../components/ui'
import { Disclosure } from '../components/SettingsParts'
import { decimal, measure } from '../lib/format'

/**
 * Look for OpenWrt devices on the local network.
 *
 * Complements the add-by-address form. Discovery cannot
 * work at all on a bridged container or on Docker Desktop — there is no layer 2
 * to sweep — so a UI that made scanning the primary path would be broken for a
 * large share of installs (ARCHITECTURE §1). Scan when it helps; type an
 * address when it does not.
 *
 * The scan probes with ubus `list` on no session: no credential is sent, no
 * session is created, nothing is written. That is stated on the screen, because
 * "let this thing scan my network" deserves an answer to "and do what to it?".
 */
export function Discover({
  onPick,
}: {
  onPick: (host: string, candidate?: Discovered) => void
}) {
  const [plan, setPlan] = useState<ScanPlan | null>(null)
  const [result, setResult] = useState<ScanResult | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  useEffect(() => {
    api
      .scanPlan()
      .then(setPlan)
      .catch((e) => setErr(e instanceof ApiError ? e.message : String(e)))
  }, [])

  async function scan() {
    setErr('')
    setBusy(true)
    setResult(null)
    try {
      setResult(await api.scan())
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="adopt-section">
      <h3 className="adopt-section-title">Find devices on this network</h3>
      {err && <Banner tone="critical">{err}</Banner>}

      {plan && (
        <p className="adopt-text">
          {plan.networks.length > 0 ? (
            <>
              Will probe <strong>{decimal(plan.hosts)}</strong> address
              {plan.hosts === 1 ? '' : 'es'} on{' '}
              {/* Comma-separated, not margin-separated. A gap made only of
                  CSS disappears in copied text and in a screen reader, so two
                  networks read as one token — "192.168.1.0/2410.7.42.0/24" is
                  what the DOM actually said. */}
              {plan.networks.map((n, i) => (
                <span key={n}>
                  {i > 0 && ', '}
                  <code>{n}</code>
                </span>
              ))}
            </>
          ) : (
            <>No local network can be swept from here.</>
          )}
        </p>
      )}

      {/* Never silent. A subnet that was not looked at is the difference
          between "your device is not there" and "I did not look", and those
          are identical in an empty result list.
          Only before a scan, though: the result carries its own copy of the
          same list, and rendering both put "2 things not scanned" on the
          screen twice. */}
      {!result && plan?.skipped && plan.skipped.length > 0 && (
        <Skipped items={plan.skipped} />
      )}

      <div className="adopt-action">
        <Button onClick={scan} aria-describedby="adopt-scan-note" disabled={busy || !plan || plan.hosts === 0}>
          {busy ? 'Scanning…' : 'Scan'}
        </Button>
        {/* The safety claim of the scan stays beside the control it governs; the rest of the explanation is one
            disclosure away, in full. A disabled Scan says why in one line. */}
        <p id="adopt-scan-note" className="adopt-help" role="note">
          {plan?.hosts === 0
            ? <>Scan is unavailable because the controller found no eligible local
              addresses. Add the router by address instead.</>
            : <>No password is sent and no session is created.</>}
        </p>
      </div>
      <Disclosure summary="What does a scan do?">
        <p>
          Probes each address for an OpenWrt management endpoint. No password is
          sent and no session is created — the check is a single unauthenticated
          request that asks the device what it can do, which stock OpenWrt
          answers to anyone who can reach it.
        </p>
      </Disclosure>

      {result && <Results result={result} onPick={onPick} />}
    </section>
  )
}

function Results({
  result,
  onPick,
}: {
  result: ScanResult
  onPick: (host: string, candidate?: Discovered) => void
}) {
  const networks = Array.isArray(result.networks) ? result.networks : []
  return (
    <div className="adopt-results">
      {/* The summary comes first and is always shown, including when nothing
          was found. "Probed 508, 12 answered, none was OpenWrt" is a result;
          an empty list on its own could equally be a broken scanner. */}
      <p className="adopt-help">
        Probed {decimal(result.swept)} address{result.swept === 1 ? '' : 'es'} in{' '}
        {measure(result.elapsed_ms / 1000, 's', 1)} · {decimal(result.answered)} answered ·{' '}
        {decimal(result.found.length)} running OpenWrt
      </p>

      {result.failures && result.failures.length > 0 && (
        <NetworkFailures failures={result.failures} />
      )}

      {result.found.length === 0 && (!result.failures || result.failures.length === 0) && (
        <Banner>
          {networks.length === 0
            ? 'No addresses were eligible for scanning.'
            : `Nothing on ${networks.join(', ')} answered as an OpenWrt device.`}{' '}
          If yours is on another subnet, or this controller is in a container
          that cannot see your LAN, add it by address — that path works
          everywhere and needs no discovery.
        </Banner>
      )}

      {result.found.map((d) => (
        <Candidate key={`${d.host}:${d.port}`} d={d} onPick={onPick} />
      ))}

      {result.skipped && result.skipped.length > 0 && <Skipped items={result.skipped} />}
    </div>
  )
}

function NetworkFailures({
  failures,
}: {
  failures: NonNullable<ScanResult['failures']>
}) {
  const networks = failures.map((f) => f.network).join(', ')
  const attempts = failures.reduce((sum, f) => sum + f.attempts, 0)
  return (
    <Banner tone="critical">
      The controller could not route to any address on {networks}. All {attempts}{' '}
      connection attempt{attempts === 1 ? '' : 's'} reported that the network or host
      was unreachable. This scan does not establish whether devices are present there.
      Check the controller host&apos;s routes and network interfaces, then scan again.
    </Banner>
  )
}

function Candidate({
  d,
  onPick,
}: {
  d: Discovered
  onPick: (host: string, candidate?: Discovered) => void
}) {
  const managed = d.known_device_id != null
  return (
    <div className="adopt-candidate">
      <div className="adopt-candidate-text">
        <div className="adopt-candidate-host">
          {d.host}
          {d.port !== 80 && `:${d.port}`}
        </div>
        <div className="adopt-help">
          {describe(d, managed)}
        </div>
      </div>
      {managed ? (
        <span className="adopt-help">
          already managed as <strong>{d.known_name}</strong>
        </span>
      ) : (
        <Button onClick={() => onPick(d.host, d)}>Adopt this</Button>
      )}
    </div>
  )
}

/**
 * What can honestly be said about a device before authenticating.
 *
 * Not the model, and not the firmware: stock OpenWrt refuses `system.board` to
 * an unauthenticated caller (measured), so anything claiming to know the model
 * here would be inventing it. What the endpoint does reveal is the shape of the
 * public rpcd object graph — how many radios have an SSID up and whether WAN-
 * named and DHCP-service objects exist. Those last two are hints, not proof
 * that the device routes or hands out leases; credentialed inspection decides
 * that.
 *
 * The caveat is dropped for a device already in the inventory, because there it
 * is simply false: the model was read at adoption and is on the row beside it.
 * Printing "model unknown until you sign in" next to "already managed as
 * Linksys WRT3200ACM" is the screen contradicting itself in one line.
 */
function describe(d: Discovered, managed: boolean): string {
  const parts: string[] = ['OpenWrt']
  if (d.signals.gateway) parts.push('WAN interface object')
  if (d.signals.radios > 0) {
    parts.push(`${d.signals.radios} radio${d.signals.radios === 1 ? '' : 's'} up`)
  } else if (d.signals.wireless) {
    parts.push('wireless, no SSID up')
  }
  if (d.signals.dhcp) parts.push('DHCP service object')
  const shape = parts.join(' · ')
  return managed ? shape : shape + ' — model unknown until you sign in'
}

function Skipped({ items }: { items: string[] }) {
  return (
    <Disclosure summary={`${decimal(items.length)} thing${items.length === 1 ? '' : 's'} not scanned`}>
      <ul>
        {items.map((s) => (
          <li key={s}>{s}</li>
        ))}
      </ul>
    </Disclosure>
  )
}
