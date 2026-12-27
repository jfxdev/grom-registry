// @vitest-environment jsdom

import { APIError } from '@/shared/api/client'
import type { Membership, PrincipalKind } from '@/shared/api/models'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { projectKeys } from '../api/projects'
import ProjectMemberTable from './ProjectMemberTable.vue'

const mocks = vi.hoisted(() => ({ listMembers: vi.fn() }))

vi.mock('../api/projects', async (importOriginal) => ({
  ...await importOriginal<typeof import('../api/projects')>(),
  listMembers: mocks.listMembers,
}))

const PAGE_SIZE = 5

function buildMembers(kind: PrincipalKind, count: number): Membership[] {
  return Array.from({ length: count }, (_, index) => ({
    projectId: 'project-1', principalKind: kind, principalId: `${kind}-${index + 1}`,
    principalName: `member-${index + 1}`, principalDetail: `detail-${index + 1}`,
    role: 'writer', source: 'manual', createdAt: '2026-07-29T00:00:00Z',
  }) as Membership)
}

function serveMembers(members: Membership[]) {
  mocks.listMembers.mockImplementation((_slug: string, _kind: string, cursor: string, query: string) => {
    const matching = members.filter((member) => member.principalName.includes(query))
    const start = Number(cursor || 0)
    const end = start + PAGE_SIZE
    return Promise.resolve({
      items: matching.slice(start, end),
      total: matching.length,
      ...(end < matching.length ? { nextCursor: String(end) } : {}),
    })
  })
}

function renderTable(kind: PrincipalKind, label: string) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(ProjectMemberTable, {
    props: { slug: 'docker', kind, label, search: '' },
    global: { plugins: [[VueQueryPlugin, { queryClient }]] },
  })
  return { ...view, queryClient }
}

describe('ProjectMemberTable', () => {
  beforeEach(() => { mocks.listMembers.mockReset() })
  afterEach(cleanup)

  it.each([
    ['user', 'Users'],
    ['service_account', 'Service accounts'],
  ] as const)('reaches every %s when there are more than one page', async (kind, label) => {
    serveMembers(buildMembers(kind, PAGE_SIZE + 1))
    renderTable(kind, label)

    expect(await screen.findByText('member-1')).toBeTruthy()
    expect(screen.getByText('6 total')).toBeTruthy()
    expect(screen.queryByText('member-6')).toBeNull()
    const next = screen.getByRole('button', { name: 'Next' }) as HTMLButtonElement
    expect(next.disabled).toBe(false)
    await fireEvent.click(next)

    expect(await screen.findByText('member-6')).toBeTruthy()
    expect(mocks.listMembers).toHaveBeenLastCalledWith('docker', kind, '5', '')
    expect(screen.getByText('6 total')).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Next' }) as HTMLButtonElement).disabled).toBe(true)
    await fireEvent.click(screen.getByRole('button', { name: 'Previous' }))
    expect(await screen.findByText('member-1')).toBeTruthy()
  })

  it('hides pagination when every member fits on one page', async () => {
    serveMembers(buildMembers('user', PAGE_SIZE))
    renderTable('user', 'Users')

    expect(await screen.findByText('member-5')).toBeTruthy()
    expect(screen.queryByRole('navigation')).toBeNull()
  })

  it('finds a member outside the current page and never sends a stale cursor with a new search', async () => {
    serveMembers(buildMembers('service_account', 12))
    const { rerender } = renderTable('service_account', 'Service accounts')
    await fireEvent.click(await screen.findByRole('button', { name: 'Next' }))
    expect(await screen.findByText('member-6')).toBeTruthy()

    await rerender({ search: 'member-12' })

    expect(await screen.findByText('member-12')).toBeTruthy()
    expect(screen.getByText('1 matching')).toBeTruthy()
    expect(mocks.listMembers.mock.calls.filter((call) => call[3] === 'member-12')).toEqual([
      ['docker', 'service_account', '', 'member-12'],
    ])
  })

  it('steps back when the last member of a page is removed', async () => {
    serveMembers(buildMembers('user', PAGE_SIZE + 1))
    const { queryClient } = renderTable('user', 'Users')
    await fireEvent.click(await screen.findByRole('button', { name: 'Next' }))
    expect(await screen.findByText('member-6')).toBeTruthy()

    serveMembers(buildMembers('user', PAGE_SIZE))
    await queryClient.invalidateQueries({ queryKey: projectKeys.members('docker') })

    expect(await screen.findByText('member-1')).toBeTruthy()
    await waitFor(() => expect(screen.getByText('5 total')).toBeTruthy())
  })

  it('keeps loaded members visible and warns when a refresh fails', async () => {
    serveMembers(buildMembers('user', 1))
    const { queryClient } = renderTable('user', 'Users')
    expect(await screen.findByText('member-1')).toBeTruthy()

    mocks.listMembers.mockRejectedValue(new APIError(500, 'internal_error', 'Membership lookup failed'))
    await queryClient.invalidateQueries({ queryKey: projectKeys.members('docker') })

    expect((await screen.findByRole('alert')).textContent).toContain('Membership lookup failed')
    expect(screen.getByText('member-1')).toBeTruthy()
  })

  it('shows a load failure instead of an empty project', async () => {
    mocks.listMembers.mockRejectedValue(new APIError(500, 'internal_error', 'Membership lookup failed'))
    renderTable('user', 'Users')

    expect((await screen.findByRole('alert')).textContent).toContain('Membership lookup failed')
    expect(screen.queryByText(/No users are assigned/)).toBeNull()
  })
})
