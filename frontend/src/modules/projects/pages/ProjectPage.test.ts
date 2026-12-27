// @vitest-environment jsdom

import { APIError } from '@/shared/api/client'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/vue'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ProjectPage from './ProjectPage.vue'

const mocks = vi.hoisted(() => ({
  sessionUser: {
    id: 'user-1',
    email: 'admin@example.com',
    username: 'admin',
    systemAdmin: true,
    createdAt: '2026-07-29T00:00:00Z',
  },
  getProject: vi.fn(),
	getRepository: vi.fn(),
  getRetentionAutomation: vi.fn(),
  listRepositories: vi.fn(),
  listMembers: vi.fn(),
  listArtifactDeletions: vi.fn(),
  listInventory: vi.fn(),
  listLifecycleRuns: vi.fn(),
  listTags: vi.fn(),
  listServiceAccounts: vi.fn(),
  listUsers: vi.fn(),
  archiveRepository: vi.fn(),
	unarchiveRepository: vi.fn(),
  removeRepository: vi.fn(),
  deleteMember: vi.fn(),
  deleteProject: vi.fn(),
  previewArtifactDeletion: vi.fn(),
  deleteArtifact: vi.fn(),
  createLifecyclePreview: vi.fn(),
  executeLifecycle: vi.fn(),
  setMember: vi.fn(),
  repositoryId: '',
  routerPush: vi.fn(),
}))

vi.mock('@/modules/auth/store/session', () => ({
  useSessionStore: () => ({ user: mocks.sessionUser }),
}))

vi.mock('@/modules/service-accounts/api/serviceAccounts', () => ({
  listServiceAccounts: mocks.listServiceAccounts,
  serviceAccountKeys: {
    all: ['service-accounts'],
    list: (includeDisabled = false) => ['service-accounts', includeDisabled ? 'all' : 'active'],
  },
}))

vi.mock('@/modules/users/api/users', () => ({
  listUsers: mocks.listUsers,
  userKeys: { all: ['users'] },
}))

vi.mock('@/modules/registry', () => ({
  createLifecyclePreview: mocks.createLifecyclePreview,
  executeLifecycle: mocks.executeLifecycle,
  listInventory: mocks.listInventory,
  listLifecycleRuns: mocks.listLifecycleRuns,
  registryKeys: {
    inventory: (project: string, repository: string) => ['registry', project, repository, 'inventory'],
    lifecycleRuns: (project: string, repository: string) => ['registry', project, repository, 'lifecycle-runs'],
  },
}))

vi.mock('../api/projects', () => ({
  archiveRepository: mocks.archiveRepository,
	unarchiveRepository: mocks.unarchiveRepository,
  deleteArtifact: mocks.deleteArtifact,
  deleteMember: mocks.deleteMember,
  deleteProject: mocks.deleteProject,
  getProject: mocks.getProject,
	getRepository: mocks.getRepository,
  getRetentionAutomation: mocks.getRetentionAutomation,
  listArtifactDeletions: mocks.listArtifactDeletions,
  listMembers: mocks.listMembers,
  listRepositories: mocks.listRepositories,
  listTags: mocks.listTags,
  previewArtifactDeletion: mocks.previewArtifactDeletion,
	removeRepository: mocks.removeRepository,
  setMember: mocks.setMember,
  projectKeys: {
    all: ['projects'],
    detail: (slug: string) => ['projects', slug],
    members: (slug: string) => ['projects', slug, 'members'],
    repositories: (slug: string) => ['projects', slug, 'repositories'],
    tags: (slug: string, repository: string) => ['projects', slug, repository, 'tags'],
    artifactDeletions: (slug: string, repository: string) => ['projects', slug, repository, 'deletions'],
    retentionAutomation: (slug: string, repository: string) => ['projects', slug, repository, 'retention-automation'],
  },
}))

vi.mock('vue-router', () => ({
  useRoute: () => ({ params: { project: 'payments', repositoryId: mocks.repositoryId || undefined } }),
  useRouter: () => ({ push: mocks.routerPush }),
}))

vi.mock('../components/RepositoryCreateModal.vue', () => ({
  default: { template: '<button type="button" @click="$emit(\'created\')">Repository created</button>' },
}))

function mountPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return mount(ProjectPage, {
    global: {
      plugins: [[VueQueryPlugin, { queryClient }]],
      stubs: { RouterLink: { template: '<a><slot /></a>' } },
    },
  })
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(ProjectPage, {
    global: {
      plugins: [[VueQueryPlugin, { queryClient }]],
      stubs: { RouterLink: { template: '<a><slot /></a>' } },
    },
  })
}

function buttonWithText(wrapper: ReturnType<typeof mountPage>, text: string) {
  const button = wrapper.findAll('button').find((candidate) => candidate.text().includes(text))
  if (!button) throw new Error(`Button not found: ${text}`)
  return button
}

type TestMember = { principalKind: string; principalName: string; principalDetail: string; [key: string]: unknown }

function mockMembers(members: TestMember[]) {
  mocks.listMembers.mockImplementation((_slug: string, kind: string, _cursor: string, query: string) => {
    const items = members.filter((member) => member.principalKind === kind
      && `${member.principalName} ${member.principalDetail}`.toLowerCase().includes(query))
    return Promise.resolve({ items, total: items.length })
  })
}

describe('ProjectPage membership management', () => {
  afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })

  beforeEach(() => {
    mocks.sessionUser.systemAdmin = true
    mocks.getProject.mockReset()
		mocks.getRepository.mockReset()
    mocks.getRetentionAutomation.mockReset()
    mocks.getRetentionAutomation.mockResolvedValue({
      repositoryId: 'repo-1',
      policyVersion: 0,
      retentionSchedule: { enabled: false, maxDeletionsPerRun: 50 },
      effectiveMaxDeletionsPerRun: 50,
      schedule: { enabled: false, window: { start: '03:00', durationMinutes: 120, timezone: 'UTC' } },
    })
    mocks.listRepositories.mockReset()
    mocks.listMembers.mockReset()
    mocks.listArtifactDeletions.mockReset()
    mocks.listInventory.mockReset()
    mocks.listLifecycleRuns.mockReset()
    mocks.listTags.mockReset()
    mocks.listServiceAccounts.mockReset()
    mocks.listUsers.mockReset()
    mocks.setMember.mockReset()
    mocks.archiveRepository.mockReset()
		mocks.unarchiveRepository.mockReset()
    mocks.removeRepository.mockReset()
    mocks.deleteMember.mockReset()
    mocks.deleteProject.mockReset()
    mocks.previewArtifactDeletion.mockReset()
    mocks.deleteArtifact.mockReset()
    mocks.createLifecyclePreview.mockReset()
    mocks.executeLifecycle.mockReset()
    mocks.routerPush.mockReset()
    mocks.repositoryId = ''
		mocks.getProject.mockResolvedValue({ id: 'project-1', slug: 'payments', name: 'Payments', canManage: true })
		mocks.getRepository.mockResolvedValue(undefined)
    mocks.listRepositories.mockResolvedValue([])
    mockMembers([])
    mocks.listArtifactDeletions.mockResolvedValue([])
    mocks.listInventory.mockResolvedValue([])
    mocks.listLifecycleRuns.mockResolvedValue([])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: [] })
    mocks.listServiceAccounts.mockResolvedValue([{
      id: 'service-1', name: 'CI', username: 'ci', description: '', createdAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listUsers.mockResolvedValue([])
    mocks.archiveRepository.mockResolvedValue(undefined)
		mocks.unarchiveRepository.mockResolvedValue(undefined)
    mocks.removeRepository.mockResolvedValue(undefined)
    mocks.deleteMember.mockResolvedValue(undefined)
    mocks.deleteProject.mockResolvedValue(undefined)
  })

  it('hides project settings from non-managers', async () => {
    mocks.sessionUser.systemAdmin = false
		mocks.getProject.mockResolvedValue({ id: 'project-1', slug: 'payments', name: 'Payments', canManage: false })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.find('button[aria-label="Project settings"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('Add service account')
  })

  it('reloads repositories after a repository is created', async () => {
    const wrapper = mountPage()
    await flushPromises()

    await buttonWithText(wrapper, 'New repository').trigger('click')
    await buttonWithText(wrapper, 'Repository created').trigger('click')
    await flushPromises()

    expect(mocks.listRepositories).toHaveBeenCalledTimes(2)
  })

  it('does not present a repository-list failure as an empty project', async () => {
    mocks.listRepositories.mockRejectedValue(new APIError(500, 'internal_error', 'Repository reconciliation failed'))

    renderPage()

    expect((await screen.findByRole('alert')).textContent).toContain('Could not load repositories')
    expect(screen.getByRole('alert').textContent).toContain('Repository reconciliation failed')
    expect(screen.queryByText('No repositories yet')).toBeNull()
  })

  it('searches repositories on the server', async () => {
    mocks.listRepositories.mockImplementation((_slug: string, query: string) => Promise.resolve(query === 'work' ? [{
      id: 'repository-2', projectId: 'project-1', name: 'worker', description: '', status: 'active',
      creationSource: 'manual', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }] : []))
    renderPage()

    await fireEvent.update(await screen.findByRole('searchbox', { name: 'Search repositories' }), 'work')

    await waitFor(() => expect(mocks.listRepositories).toHaveBeenLastCalledWith('payments', 'work', ''))
    expect(await screen.findByText('worker')).toBeTruthy()
  })

  it('shows a no-matches empty state when a repository search finds nothing', async () => {
    mocks.listRepositories.mockImplementation((_slug: string, query: string) => Promise.resolve(query ? [] : [{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'manual', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }]))
    renderPage()
    await screen.findByText('api')

    await fireEvent.update(screen.getByRole('searchbox', { name: 'Search repositories' }), 'nothing-like-this')

    expect(await screen.findByText('No matching repositories')).toBeTruthy()
  })

  it('keeps loaded repositories visible when a refetch fails', async () => {
    mocks.listRepositories
      .mockResolvedValueOnce([{
        id: 'repository-1',
        projectId: 'project-1',
        name: 'api',
        description: '',
        status: 'active',
        creationSource: 'manual',
        profile: 'unknown',
        profileSource: 'none',
        profileConfidence: 'none',
        profileNeedsReview: false,
        policies: [],
      }])
      .mockRejectedValueOnce(new APIError(500, 'internal_error', 'Repository reconciliation failed'))
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('api')
    await buttonWithText(wrapper, 'New repository').trigger('click')
    await buttonWithText(wrapper, 'Repository created').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('api')
    expect(wrapper.get('[role="alert"]').text()).toContain('Could not refresh repositories')
    expect(wrapper.get('[role="alert"]').text()).toContain('Repository reconciliation failed')
  })

  it('uses the labelled delete button for project deletion', async () => {
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.get('button[aria-label="Project settings"]').trigger('click')
    await buttonWithText(wrapper, 'Danger zone').trigger('click')
    const deleteButton = buttonWithText(wrapper, 'Delete project')

    expect(deleteButton.classes()).toContain('grom-button-variant-delete')
    expect(deleteButton.get('.lucide-trash-2')).toBeTruthy()
  })

  it('shows API errors in the member dialog', async () => {
    mocks.setMember.mockRejectedValue(new APIError(403, 'forbidden', 'Member assignment denied'))
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.get('button[aria-label="Project settings"]').trigger('click')
    await buttonWithText(wrapper, 'Add member').trigger('click')
    const memberForm = wrapper.get('form[aria-labelledby="add-member-title"]')
    await memberForm.findAll('select')[1]!.setValue('service-1')
    await memberForm.trigger('submit')
    await flushPromises()

    expect(mocks.setMember).toHaveBeenCalledWith('payments', 'service_account', 'service-1', 'reader')
    expect(wrapper.get('[role="alert"]').text()).toContain('Member assignment denied')
  })

  it('shows feedback when a command cannot be copied', async () => {
    vi.stubGlobal('navigator', {})
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1',
      projectId: 'project-1',
      name: 'api',
      description: '',
      status: 'active',
      creationSource: 'push',
      profile: 'container_image',
      profileSource: 'inferred',
      profileConfidence: 'high',
      profileNeedsReview: false,
      policyVersion: 0,
      policies: [],
      createdAt: '2026-07-29T00:00:00Z',
      updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: ['latest'] })
    mocks.repositoryId = 'repository-1'
    const wrapper = mountPage()
    await flushPromises()

    await buttonWithText(wrapper, 'Copy pull').trigger('click')
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toContain('Could not copy the command')
    expect(wrapper.text()).not.toContain('Copied')
  })

  it('renders repository history and manifest details for an administrator', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'push', profile: 'mixed', profileSource: 'inferred', profileConfidence: 'low',
      profileNeedsReview: true, policyVersion: 2, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: ['stable'] })
    mocks.listInventory.mockResolvedValue([{
      id: 'manifest-1', digest: 'sha256:abc', mediaType: '', artifactType: '', subjectDigest: 'sha256:subject',
      observedKind: 'container_image', artifactRelationship: 'referrer', classificationSource: 'inferred', classificationConfidence: 'high',
      manifestSize: 42, state: 'active', firstSeenAt: '2026-07-29T00:00:00Z', lastSeenAt: '2026-07-30T00:00:00Z', tags: [],
    }])
    mocks.listArtifactDeletions.mockResolvedValue([{
      id: 'deletion-1', repository: 'api', digest: 'sha256:old', affectedTags: [], reason: '', status: 'failed',
      message: 'blocked', startedAt: '2026-07-29T00:00:00Z', completedAt: null,
    }])
    mocks.listLifecycleRuns.mockResolvedValue([{
      id: 'run-1', repository: 'api', previewId: 'preview-1', reason: 'clean up', status: 'failed',
      startedAt: '2026-07-29T00:00:00Z', completedAt: null, items: [],
    }])
    mocks.repositoryId = 'repository-1'

    renderPage()

    expect(await screen.findByText(/Different primary artifact types/)).toBeTruthy()
    expect(await screen.findByText('stable')).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: 'Digest' })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: 'Compressed size' })).toBeTruthy()
    // Nothing under this tag declares an operating system or architecture, so
    // the platform column is dropped rather than filled with separators.
    expect(screen.queryByRole('columnheader', { name: 'OS/ARCH' })).toBeNull()
    expect(await screen.findByText('Deletion history')).toBeTruthy()
    expect(await screen.findByText(/No reason/)).toBeTruthy()
    const inventory = screen.getByRole('button', { name: /Manifest inventory/ })
    expect(inventory.getAttribute('aria-expanded')).toBe('true')
    await fireEvent.click(await screen.findByRole('button', { name: /sha256:abc/ }))
    expect(screen.getByRole('dialog', { name: 'Manifest details' })).toBeTruthy()
    expect(screen.getAllByText('Active')).not.toHaveLength(0)
    expect(screen.getByText('sha256:subject')).toBeTruthy()
  })

  it('keeps the platform column for container images and drops Docker wording for artifact repositories', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'push', profile: 'container_image', profileSource: 'inferred', profileConfidence: 'high',
      profileNeedsReview: false, policyVersion: 1, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: ['stable'] })
    mocks.listInventory.mockResolvedValue([{
      id: 'manifest-1', digest: 'sha256:abc', mediaType: 'application/vnd.oci.image.manifest.v1+json', artifactType: '',
      subjectDigest: '', observedKind: 'container_image', artifactRelationship: 'primary',
      classificationSource: 'inferred', classificationConfidence: 'high', manifestSize: 42, state: 'active',
      firstSeenAt: '2026-07-29T00:00:00Z', lastSeenAt: '2026-07-30T00:00:00Z', tags: ['stable'],
      platforms: [{ digest: 'sha256:abc', os: 'linux', architecture: 'amd64', compressedSize: 1000 }],
    }])
    mocks.repositoryId = 'repository-1'

    renderPage()

    expect(await screen.findByText('stable')).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: 'OS/ARCH' })).toBeTruthy()
    expect(screen.getAllByText('Container image').length).toBeGreaterThan(0)
  })

  it('offers an ORAS pull command for an OpenTofu module repository', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    vi.stubGlobal('navigator', { clipboard: { writeText } })
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'vpc', description: '', status: 'active',
      creationSource: 'push', profile: 'opentofu_module', profileSource: 'inferred', profileConfidence: 'high',
      profileNeedsReview: false, policyVersion: 1, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/vpc', tags: ['1.0.0'] })
    mocks.listInventory.mockResolvedValue([{
      id: 'manifest-1', digest: 'sha256:module', mediaType: 'application/vnd.oci.image.manifest.v1+json',
      artifactType: 'application/vnd.opentofu.modulepkg', subjectDigest: '', observedKind: 'opentofu_module',
      artifactRelationship: 'primary', classificationSource: 'artifact_type', classificationConfidence: 'high',
      manifestSize: 42, state: 'active', firstSeenAt: '2026-07-29T00:00:00Z', lastSeenAt: '2026-07-30T00:00:00Z',
      tags: ['1.0.0'], platforms: [{ digest: 'sha256:module', os: '', architecture: '', compressedSize: 4098 }],
    }])
    mocks.repositoryId = 'repository-1'

    renderPage()

    expect(await screen.findByText('1.0.0')).toBeTruthy()
    expect(screen.getAllByText('OpenTofu module').length).toBeGreaterThan(0)
    expect(screen.queryByRole('columnheader', { name: 'OS/ARCH' })).toBeNull()

    await fireEvent.click(screen.getByRole('button', { name: /Copy pull/ }))
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining('oras pull'))
    expect(writeText).not.toHaveBeenCalledWith(expect.stringContaining('docker pull'))
    vi.unstubAllGlobals()
  })

  it('summarizes policies, latest push provenance, and push instructions', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-08-31T12:00:00Z'))
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'push', profile: 'container_image', profileSource: 'inferred', profileConfidence: 'high',
      profileNeedsReview: false, policyVersion: 5, createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
      policies: [
        { id: 'retention', type: 'retention', enabled: true, tagPatterns: ['pr-*'], expireAfterDays: 30, expireAfterDaysEnabled: true, keepLast: 5, keepLastEnabled: true, untaggedGraceDays: 7, untaggedGraceDaysEnabled: true },
        { id: 'protection', type: 'tag_protection', enabled: true, tagPatterns: ['stable'], preventDeletion: true, preventOverwrite: true, excludeFromLifecycle: true },
        { id: 'immutable', type: 'immutability', enabled: true, tagPatterns: ['v*'], preventOverwrite: true },
        { id: 'naming', type: 'tag_naming', enabled: true, allowedPatterns: ['latest', 'v*'] },
        { id: 'deletion', type: 'manual_deletion', enabled: true, requireReason: true },
      ],
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: ['stable'] })
    mocks.listInventory.mockResolvedValue([{
      id: 'manifest-1', digest: 'sha256:stable', mediaType: '', artifactType: '', subjectDigest: '',
      observedKind: 'container_image', artifactRelationship: 'primary', classificationSource: 'inferred', classificationConfidence: 'high',
      manifestSize: 42, state: 'active', firstSeenAt: '2026-07-29T00:00:00Z', lastSeenAt: '2026-08-30T12:00:00Z',
      lastPushedAt: '2026-08-30T12:00:00Z', lastPushedBy: 'release-bot', tags: ['stable'],
    }])
    mocks.repositoryId = 'repository-1'

    renderPage()

    expect(await screen.findByLabelText('Repository overview')).toBeTruthy()
    expect(screen.getByRole('button', { name: /Manifest inventory/ }).getAttribute('aria-expanded')).toBe('true')
    expect(await screen.findByText('stable')).toBeTruthy()
    expect(await screen.findByText('Last pushed 1 day ago by release-bot')).toBeTruthy()
    expect(screen.getByText('Removes tags matching pr-* older than 30 days. Always keeps the last 5 tags matching pr-*. Cleans untagged artifacts after 7 days.')).toBeTruthy()
    expect(screen.getByText('Protects tags matching stable from deletion, overwrite, automatic lifecycle cleanup.')).toBeTruthy()
    expect(screen.getByText('Blocks tag overwrite for tags matching v*.')).toBeTruthy()
    expect(screen.getByText('Only allows tags matching latest, v*.')).toBeTruthy()
    expect(screen.getByText('Requires a reason before manual deletion.')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Manage' })).toBeTruthy()
    expect(screen.getByLabelText('Accounting').textContent).toContain('Logical OCI content attributed to this repository.')
    expect(screen.getByLabelText('Accounting').textContent).toContain('Counts live descriptors once within this repository')

    await fireEvent.click(screen.getAllByRole('button', { name: 'Instructions' })[0]!)
    expect(screen.getByRole('dialog', { name: 'Push instructions' })).toBeTruthy()
    expect(screen.getByText('Push an image')).toBeTruthy()
  })

  it('shows the scheduled retention state and labels scheduled lifecycle runs', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'push', profile: 'container_image', profileSource: 'inferred', profileConfidence: 'high',
      profileNeedsReview: false, policyVersion: 3, policies: [], retentionSchedule: { enabled: true, maxDeletionsPerRun: 20 },
      createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: [] })
    mocks.listInventory.mockResolvedValue([])
    mocks.listArtifactDeletions.mockResolvedValue([])
    mocks.listLifecycleRuns.mockResolvedValue([{
      id: 'run-1', repository: 'api', previewId: 'preview-1', reason: 'Scheduled retention for the maintenance window',
      status: 'completed', trigger: 'scheduled', startedAt: '2026-07-29T03:00:00Z', completedAt: '2026-07-29T03:01:00Z', items: [],
    }])
    mocks.getRetentionAutomation.mockResolvedValue({
      repositoryId: 'repository-1',
      policyVersion: 3,
      retentionSchedule: { enabled: true, maxDeletionsPerRun: 20 },
      effectiveMaxDeletionsPerRun: 20,
      schedule: {
        enabled: true,
        window: { start: '03:00', durationMinutes: 90, timezone: 'America/Sao_Paulo' },
        nextRunAt: '2026-07-30T06:00:00Z',
        lastAttempt: {
          status: 'partially_completed', message: '20 deleted, 0 skipped, 0 failed, 4 deferred to a later window.',
          windowAt: '2026-07-29T06:00:00Z', runId: 'run-1', startedAt: '2026-07-29T06:00:00Z',
          completedAt: '2026-07-29T06:01:00Z', updatedAt: '2026-07-29T06:01:00Z',
        },
      },
    })
    mocks.repositoryId = 'repository-1'

    renderPage()

    expect(await screen.findByText('Daily at 03:00 (America/Sao_Paulo) for 1h 30m')).toBeTruthy()
    expect(screen.getByText('Up to 20 digests per run, oldest first.')).toBeTruthy()
    expect(screen.getByText('Partially completed')).toBeTruthy()
    expect(screen.getByText('20 deleted, 0 skipped, 0 failed, 4 deferred to a later window.')).toBeTruthy()
    expect(await screen.findByText(/Scheduled lifecycle/)).toBeTruthy()
    expect(mocks.getRetentionAutomation).toHaveBeenCalledWith('payments', 'repository-1')
  })

  it('renders an untagged manifest when a stale response contains null tags', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'push', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listInventory.mockResolvedValue([{
      id: 'manifest-1', digest: 'sha256:untagged', mediaType: '', artifactType: '', subjectDigest: '',
      observedKind: 'container_image', artifactRelationship: 'primary', classificationSource: 'inferred', classificationConfidence: 'high',
      manifestSize: 42, state: 'deleted', firstSeenAt: '2026-07-29T00:00:00Z', lastSeenAt: '2026-07-30T00:00:00Z', tags: null,
    }])
    mocks.repositoryId = 'repository-1'

    renderPage()

    expect(await screen.findByText(/Historical record.*42 B manifest metadata/)).toBeTruthy()
  })

  it('renders tags in the order returned by the server, requests the default sort, and searches tags and manifests on the server', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'push', profile: 'container_image', profileSource: 'inferred', profileConfidence: 'high',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    const newerManifest = {
      id: 'manifest-newer', digest: 'sha256:newer', mediaType: '', artifactType: '', subjectDigest: '',
      observedKind: 'container_image', artifactRelationship: 'primary', classificationSource: 'inferred', classificationConfidence: 'high',
      manifestSize: 42, state: 'active', firstSeenAt: '2026-07-29T00:00:00Z', lastSeenAt: '2026-08-30T12:00:00Z',
      lastPushedAt: '2026-08-30T12:00:00Z', tags: ['newer'],
    }
    const olderManifest = {
      id: 'manifest-older', digest: 'sha256:older', mediaType: '', artifactType: '', subjectDigest: '',
      observedKind: 'container_image', artifactRelationship: 'primary', classificationSource: 'inferred', classificationConfidence: 'high',
      manifestSize: 42, state: 'active', firstSeenAt: '2026-07-29T00:00:00Z', lastSeenAt: '2026-08-01T12:00:00Z',
      lastPushedAt: '2026-08-01T12:00:00Z', tags: ['older'],
    }
    mocks.listTags.mockImplementation((_slug: string, _repository: string, query: string) => {
      const q = query.toLowerCase()
      return Promise.resolve({ name: 'payments/api', tags: ['newer', 'older'].filter((tag) => !q || tag.includes(q)) })
    })
    mocks.listInventory.mockImplementation((_slug: string, _repository: string, query: string) => {
      const q = query.toLowerCase()
      return Promise.resolve([newerManifest, olderManifest].filter((manifest) => !q || manifest.digest.toLowerCase().includes(q) || manifest.tags.some((tag) => tag.includes(q))))
    })
    mocks.repositoryId = 'repository-1'

    renderPage()

    await screen.findByText('newer')
    const tagsPanel = screen.getByRole('heading', { name: 'Tags' }).closest('.repo-panel')!
    expect(Array.from(tagsPanel.querySelectorAll('.space-y-3 > section')).map((card) => card.querySelector('code')?.textContent)).toEqual(['newer', 'older'])

    const filter = screen.getByRole('searchbox', { name: 'Filter tags and digests' })
    await fireEvent.update(filter, 'newer')
    await waitFor(() => expect(mocks.listTags).toHaveBeenLastCalledWith('payments', 'api', 'newer', 'newest', ''))
    await waitFor(() => expect(Array.from(tagsPanel.querySelectorAll('.space-y-3 > section')).map((card) => card.querySelector('code')?.textContent)).toEqual(['newer']))

    await fireEvent.update(filter, 'sha256:older')
    await waitFor(() => expect(mocks.listTags).toHaveBeenLastCalledWith('payments', 'api', 'sha256:older', 'newest', ''))
    await waitFor(() => expect(Array.from(tagsPanel.querySelectorAll('.space-y-3 > section')).map((card) => card.querySelector('code')?.textContent)).toEqual([]))
    const inventoryToggle = screen.getByRole('button', { name: /Manifest inventory/ })
    if (inventoryToggle.getAttribute('aria-expanded') !== 'true') {
      await fireEvent.click(inventoryToggle)
    }
    expect(screen.queryByText('sha256:newer')).toBeNull()
    expect(screen.getAllByText('sha256:older')).not.toHaveLength(0)
  })

  it('loads a routed repository that is outside the current list page', async () => {
    mocks.repositoryId = 'repository-2'
    mocks.getRepository.mockResolvedValue({
      id: 'repository-2', projectId: 'project-1', name: 'worker', description: '', status: 'active',
      creationSource: 'push', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    })
    const wrapper = mountPage()
    await flushPromises()

    expect(mocks.getRepository).toHaveBeenCalledWith('payments', 'repository-2')
    expect(wrapper.get('#repository-details-title').text()).toBe('worker')
  })

  it('confirms archiving, and can unarchive or remove an archived repository', async () => {
    const activeRepository = {
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'manual', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }
    mocks.listRepositories.mockResolvedValue([activeRepository])
    mocks.repositoryId = 'repository-1'
    renderPage()
    await fireEvent.click(await screen.findByRole('button', { name: 'Archive' }))
    expect(mocks.archiveRepository).not.toHaveBeenCalled()
    const archiveDialog = screen.getByRole('dialog', { name: 'Archive repository' })
    expect(archiveDialog.textContent).toContain('New pushes will be blocked')
    await fireEvent.submit(within(archiveDialog).getByRole('button', { name: 'Archive repository' }).closest('form')!)
    await waitFor(() => expect(mocks.archiveRepository).toHaveBeenCalledWith('payments', 'repository-1'))

    mocks.listRepositories.mockResolvedValue([{ ...activeRepository, status: 'archived' }])
    cleanup()
    renderPage()
    await fireEvent.click(await screen.findByRole('button', { name: 'Unarchive' }))
    await waitFor(() => expect(mocks.unarchiveRepository).toHaveBeenCalledWith('payments', 'repository-1'))
    await fireEvent.click(await screen.findByRole('button', { name: 'Remove logical record' }))
    const dialog = screen.getByRole('dialog', { name: 'Remove logical repository' })
    await fireEvent.submit(within(dialog).getByRole('button', { name: 'Remove record' }).closest('form')!)
    await waitFor(() => expect(mocks.removeRepository).toHaveBeenCalledWith('payments', 'repository-1'))
  })

  it('reviews and executes an eligible lifecycle run', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'manual', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.createLifecyclePreview.mockResolvedValue({
      id: 'preview-1', repository: 'api', inventoryAt: '2026-07-29T00:00:00Z', policyVersion: 1, evaluatorVersion: 1,
      eligibleCount: 1, retainedCount: 1, blockedCount: 1,
      items: [
        { id: 'item-1', digest: 'sha256:eligible', decision: 'eligible', tags: ['old'], reasons: ['expired'] },
        { id: 'item-2', digest: 'sha256:retained', decision: 'retained', tags: [], reasons: ['keep'] },
        { id: 'item-3', digest: 'sha256:blocked', decision: 'blocked', tags: [], reasons: ['referrer'] },
      ],
    })
    mocks.executeLifecycle.mockResolvedValue({
      id: 'run-1', repository: 'api', previewId: 'preview-1', reason: 'retention', status: 'completed',
      startedAt: '2026-07-29T00:00:00Z', completedAt: '2026-07-29T00:01:00Z',
      items: [{ id: 'item-1', digest: 'sha256:eligible', status: 'deleted', message: '' }, { id: 'item-2', digest: 'sha256:retained', status: 'skipped', message: 'retained' }],
    })
    mocks.repositoryId = 'repository-1'
    renderPage()
    await fireEvent.click(await screen.findByRole('button', { name: 'Review lifecycle' }))
    await waitFor(() => expect(mocks.createLifecyclePreview).toHaveBeenCalledWith('payments', 'api'))
    expect(await screen.findByText(/sha256:blocked/)).toBeTruthy()
    expect(screen.getAllByText('Untagged')).not.toHaveLength(0)
    const dialog = screen.getByText('Lifecycle dry-run').closest('dialog')!
    await fireEvent.update(within(dialog).getByLabelText('Execution reason'), 'retention')
    await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete 1 eligible' }))
    await waitFor(() => expect(mocks.executeLifecycle).toHaveBeenCalledWith('payments', 'preview-1', 'retention'))
    expect(await screen.findByText(/1 deleted,/)).toBeTruthy()
  })

  it('shows blocked artifact-deletion details and requires a policy reason', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'manual', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: ['stable'] })
    mocks.previewArtifactDeletion.mockResolvedValue({
      repository: 'api', digest: 'sha256:stable', affectedTags: [], requiresReason: true,
      blockedReasons: ['The manifest has referrers'], relatedArtifacts: ['sha256:signature'], childDigests: [],
    })
    mocks.repositoryId = 'repository-1'
    renderPage()
    await fireEvent.click(await screen.findByRole('button', { name: 'Delete stable' }))
    expect(await screen.findByText('The manifest has referrers')).toBeTruthy()
    expect(screen.getByText('sha256:signature')).toBeTruthy()
    expect(screen.getByText('Untagged manifest')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Delete artifact' }).hasAttribute('disabled')).toBe(true)
  })

  it('refreshes repository state and reports a persisted partial deletion', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'manual', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listTags.mockResolvedValue({ name: 'payments/api', tags: ['stable'] })
    mocks.previewArtifactDeletion.mockResolvedValue({
      repository: 'api', digest: 'sha256:index', affectedTags: ['stable'], requiresReason: false,
      blockedReasons: [], relatedArtifacts: [], childDigests: ['sha256:child'],
    })
    mocks.deleteArtifact.mockResolvedValue({
      id: 'deletion-1', repositoryId: 'repository-1', repository: 'api', digest: 'sha256:index',
      affectedTags: ['stable'], actorId: 'user-1', reason: '', status: 'failed',
      message: 'child manifest gained an external reference', startedAt: '2026-08-12T00:00:00Z',
      completedAt: '2026-08-12T00:00:01Z',
    })
    mocks.repositoryId = 'repository-1'
    renderPage()

    await fireEvent.click(await screen.findByRole('button', { name: 'Delete stable' }))
    await fireEvent.click(await screen.findByRole('button', { name: 'Delete artifact' }))

    expect(mocks.deleteArtifact).toHaveBeenCalledWith('payments', expect.objectContaining({
      expectedChildDigests: ['sha256:child'],
    }))
    expect(await screen.findByText('child manifest gained an external reference')).toBeTruthy()
    expect(screen.queryByRole('dialog', { name: 'Delete artifact' })).toBeNull()
  })

  it('opens a repository in its dedicated route', async () => {
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'api', description: '', status: 'active',
      creationSource: 'manual', profile: 'unknown', profileSource: 'none', profileConfidence: 'none',
      profileNeedsReview: false, policyVersion: 0, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    const wrapper = mountPage()
    await flushPromises()

    await buttonWithText(wrapper, 'payments/api').trigger('click')

    expect(mocks.routerPush).toHaveBeenCalledWith({
      name: 'repository-detail',
      params: { project: 'payments', repositoryId: 'repository-1' },
    })
  })

  it('manages existing members and surfaces removal errors', async () => {
    mockMembers([{
      principalKind: 'user', principalId: 'user-2', principalName: 'writer', principalDetail: 'user@example.com', role: 'writer', createdAt: '2026-07-29T00:00:00Z',
    }])
    mocks.listUsers.mockResolvedValue([{ id: 'user-2', email: 'user@example.com', username: 'writer', systemAdmin: false, createdAt: '2026-07-29T00:00:00Z' }])
    mocks.deleteMember.mockRejectedValue(new APIError(409, 'conflict', 'Member removal denied'))
    renderPage()
    await fireEvent.click(await screen.findByRole('button', { name: 'Project settings' }))
    await fireEvent.click(await screen.findByRole('button', { name: 'Change role for writer' }))
    const memberDialog = screen.getByRole('dialog', { name: 'Change role' })
    expect(within(memberDialog).queryByLabelText('Principal type')).toBeNull()
    expect(within(memberDialog).queryByLabelText('Principal')).toBeNull()
    expect(within(memberDialog).getByText('writer')).toBeTruthy()
    await fireEvent.update(within(memberDialog).getByLabelText('Role'), 'admin')
    await fireEvent.submit(within(memberDialog).getByRole('button', { name: 'Save role' }).closest('form')!)
    await waitFor(() => expect(mocks.setMember).toHaveBeenCalledWith('payments', 'user', 'user-2', 'admin'))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Change role' })).toBeNull())
    await fireEvent.click(screen.getByRole('button', { name: 'Remove user member' }))
    const removalDialog = screen.getByRole('dialog', { name: 'Remove member' })
    expect(removalDialog.textContent).toContain('loses project access')
    await fireEvent.submit(within(removalDialog).getByRole('button', { name: 'Remove member' }).closest('form')!)
    await waitFor(() => expect(mocks.deleteMember).toHaveBeenCalledWith('payments', 'user', 'user-2'))
    expect((await screen.findByText(/Member removal denied/)).textContent).toContain('Member removal denied')
  })

  it('uses a kind-based removal label for service accounts', async () => {
    mockMembers([{
      principalKind: 'service_account', principalId: 'service-1', principalName: 'Payments CI', principalDetail: 'payments-ci', role: 'writer', createdAt: '2026-07-29T00:00:00Z',
    }])
    renderPage()

    await fireEvent.click(await screen.findByRole('button', { name: 'Project settings' }))

    expect((await screen.findByRole('button', { name: 'Change role for Payments CI' })).className).toContain('grom-button-variant-cyan')
    expect(screen.getByRole('button', { name: 'Remove service account member' }).className).toContain('grom-button-variant-delete')
    expect(screen.getByTitle('Service account')).toBeTruthy()
  })

  it('separates users and service accounts into matching member tables', async () => {
    mockMembers([
      { principalKind: 'user', principalId: 'user-2', principalName: 'writer', principalDetail: 'user@example.com', role: 'writer', createdAt: '2026-07-29T00:00:00Z' },
      { principalKind: 'service_account', principalId: 'service-1', principalName: 'Payments CI', principalDetail: 'payments-ci', role: 'reader', createdAt: '2026-07-29T00:00:00Z' },
    ])
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.get('button[aria-label="Project settings"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('.member-tables').findAll('.member-table')).toHaveLength(2)
    expect(wrapper.text()).toContain('Users')
    expect(wrapper.text()).toContain('Service accounts')
  })

  it('searches members of both kinds on the server and shows their names instead of IDs', async () => {
    mockMembers([
      { principalKind: 'user', principalId: 'user-2', principalName: 'deployer', principalDetail: 'deployer@example.com', role: 'writer', createdAt: '2026-07-29T00:00:00Z' },
      { principalKind: 'service_account', principalId: 'service-1', principalName: 'Deploy bot', principalDetail: 'deploy-bot', role: 'writer', createdAt: '2026-07-29T00:00:00Z' },
      { principalKind: 'service_account', principalId: 'service-2', principalName: 'Scanner', principalDetail: 'scanner', role: 'reader', createdAt: '2026-07-29T00:00:00Z' },
    ])
    renderPage()

    await fireEvent.click(await screen.findByRole('button', { name: 'Project settings' }))
    expect(await screen.findByText('Scanner')).toBeTruthy()
    await fireEvent.update(screen.getByRole('searchbox', { name: 'Search members' }), 'deploy')

    expect(await screen.findByText('Deploy bot')).toBeTruthy()
    expect(await screen.findByText('deployer')).toBeTruthy()
    expect(mocks.listMembers).toHaveBeenCalledWith('payments', 'user', '', 'deploy')
    expect(mocks.listMembers).toHaveBeenCalledWith('payments', 'service_account', '', 'deploy')
    expect(screen.queryByText('Scanner')).toBeNull()
    expect(screen.queryByText('service-1')).toBeNull()
  })

  it('shows a project-deletion error without leaving the confirmation dialog', async () => {
    mocks.deleteProject.mockRejectedValue(new APIError(409, 'project_not_empty', 'Project still contains repositories'))
    renderPage()
    await fireEvent.click(await screen.findByRole('button', { name: 'Project settings' }))
    await fireEvent.click(await screen.findByRole('button', { name: /Danger zone/ }))
    await fireEvent.click(await screen.findByRole('button', { name: 'Delete project' }))
    const dialog = screen.getByRole('dialog', { name: 'Delete project' })
    await fireEvent.submit(within(dialog).getByRole('button', { name: 'Delete project' }).closest('form')!)

    expect(await screen.findByText('Project still contains repositories')).toBeTruthy()
    expect(screen.getByRole('dialog', { name: 'Delete project' })).toBeTruthy()
  })

  it('presents pull-through projects as read-only mirrors', async () => {
    mocks.getProject.mockResolvedValue({
      id: 'project-1', slug: 'payments', name: 'Payments', canManage: true,
      mode: 'pull_through', upstream: 'dockerhub',
    })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('Pull-through · dockerhub')
    expect(wrapper.text()).toContain('The first authorized pull creates one automatically.')
    expect(wrapper.findAll('button').some((button) => button.text().includes('New repository'))).toBe(false)

    await buttonWithText(wrapper, 'Instructions').trigger('click')
    expect(wrapper.text()).toContain('Pull instructions')
    expect(wrapper.text()).toContain('The first authorized pull imports the image.')
    expect(wrapper.text()).toContain('Replace <tag> with an upstream tag')
    expect(wrapper.text()).toContain('/payments/repository:<tag>')
    expect(wrapper.text()).not.toContain('Push an image')
  })

  it('describes the profile of an imported pull-through repository', async () => {
    mocks.getProject.mockResolvedValue({
      id: 'project-1', slug: 'payments', name: 'Payments', canManage: true,
      mode: 'pull_through', upstream: 'dockerhub',
    })
    mocks.listRepositories.mockResolvedValue([{
      id: 'repository-1', projectId: 'project-1', name: 'alpine', description: '', status: 'active',
      creationSource: 'pull_through', profile: 'container_image', profileSource: 'inferred', profileConfidence: 'high',
      profileNeedsReview: false, policyVersion: 1, policies: [], createdAt: '2026-07-29T00:00:00Z', updatedAt: '2026-07-29T00:00:00Z',
    }])
    mocks.repositoryId = 'repository-1'

    renderPage()

    expect(await screen.findByText('high confidence · inferred from imported content')).toBeTruthy()
    expect(screen.queryByText(/inferred from uploaded content/)).toBeNull()
  })

  it('labels Writer as pull-only in pull-through projects', async () => {
    mocks.getProject.mockResolvedValue({
      id: 'project-1', slug: 'payments', name: 'Payments', canManage: true,
      mode: 'pull_through', upstream: 'dockerhub',
    })
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.get('button[aria-label="Project settings"]').trigger('click')
    await buttonWithText(wrapper, 'Add member').trigger('click')
    const memberForm = wrapper.get('form[aria-labelledby="add-member-title"]')
    const writer = memberForm.get('option[value="writer"]')
    expect(writer.text()).toBe('Writer · pull')
  })

  it('labels Writer with push in standard projects', async () => {
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.get('button[aria-label="Project settings"]').trigger('click')
    await buttonWithText(wrapper, 'Add member').trigger('click')
    const memberForm = wrapper.get('form[aria-labelledby="add-member-title"]')
    expect(memberForm.get('option[value="writer"]').text()).toBe('Writer · pull and push')
  })
})
