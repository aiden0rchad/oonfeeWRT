import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ComponentProps } from 'react'
import type { SessionInfo } from '../lib/api'
import { AccountsPage } from './AccountsPage'

const children = vi.hoisted(() => ({ account: vi.fn() }))

vi.mock('./Account', () => ({ Account: (props: unknown) => {
  children.account(props)
  return <div>Personal account controls</div>
} }))

const owner: SessionInfo = {
  admin_id: 1, username: 'owner', role: 'owner', role_label: 'Owner',
  csrf: 'token', reauthenticated_until: null,
}

function propsFor(session = owner): ComponentProps<typeof AccountsPage> {
  return { session, onCurrentSessionRevoked: vi.fn(), onManageAccounts: vi.fn() }
}

describe('My account page', () => {
  beforeEach(() => vi.clearAllMocks())

  it.each(['owner', 'admin', 'operator', 'viewer'] as const)(
    'is one page with no tabs for %s; only an owner is given Manage accounts', (role) => {
      const props = propsFor({ ...owner, role })
      render(<AccountsPage {...props} />)

      expect(screen.queryAllByRole('heading', { level: 1 })).toHaveLength(0) // the shell owns the page's h1
      expect(screen.queryAllByRole('tab')).toHaveLength(0)
      expect(screen.getByText('Personal account controls')).toBeTruthy()
      expect(children.account).toHaveBeenLastCalledWith({
        session: props.session,
        onCurrentSessionRevoked: props.onCurrentSessionRevoked,
        onManageAccounts: role === 'owner' ? props.onManageAccounts : undefined,
      })
    },
  )

  it('drops Manage accounts the moment the role is no longer owner', () => {
    const props = propsFor()
    const view = render(<AccountsPage {...props} />)
    expect(children.account).toHaveBeenLastCalledWith(expect.objectContaining({ onManageAccounts: props.onManageAccounts }))
    view.rerender(<AccountsPage {...props} session={{ ...owner, role: 'viewer', role_label: 'Read only' }} />)
    expect(children.account).toHaveBeenLastCalledWith(expect.objectContaining({ onManageAccounts: undefined }))
  })
})
