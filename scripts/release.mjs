import { execFileSync } from 'node:child_process'
import { hash } from 'node:crypto'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'

const { GITHUB_REF, GITHUB_REPOSITORY, GITHUB_API_URL, GH_TOKEN } = process.env
const { version, build: { productName } } = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'))
const tag = `v${version}`
const versionPattern = /^(?:0|[1-9]\d{0,8})(?:\.(?:0|[1-9]\d{0,8})){2,3}$/
const repositoryPattern = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/
const artifactPrefix = `${productName.replaceAll(' ', '-')}-${version}`
const names = ['x64.exe', 'linux-x64.tar.gz', 'macos-arm64.zip'].map(suffix => `${artifactPrefix}-${suffix}`)

function checkReadme(repository) {
  if (!repositoryPattern.test(repository ?? '')) throw new Error('Specify a GitHub repository as OWNER/REPO')
  const readme = readFileSync(new URL('../README.md', import.meta.url), 'utf8')
  const downloads = (readme.split(/^## 下载[ \t]*\r?$/m)[1] ?? '').split(/^## /m)[0]
  const releaseUrl = `https://github.com/${repository}/releases`
  const required = [
    `| 平台 | ${version} 正式版 |`,
    `**${version} 正式版**`,
    `](${releaseUrl}/tag/${tag})`,
    ...names.map(name => `](${releaseUrl}/download/${tag}/${name})`),
  ]
  const missing = required.filter(item => !downloads.includes(item))
  if (missing.length) {
    throw new Error(`Update the README.md download section for ${tag}. Missing entries:\n${missing.join('\n')}`)
  }
  console.log(`README.md download section matches ${tag}.`)
}

if (process.argv[2] === '--check-readme') {
  checkReadme(process.argv[3] ?? GITHUB_REPOSITORY)
  process.exit(0)
}

const mainRef = 'refs/heads/main'
const tagRef = `refs/tags/${tag}`
const fromMain = GITHUB_REF === mainRef
if (!versionPattern.test(version) || (!fromMain && GITHUB_REF !== tagRef)) {
  throw new Error(`Release tag must match package.json version: ${tag}`)
}
if (!repositoryPattern.test(GITHUB_REPOSITORY ?? '') ||
    GITHUB_API_URL !== 'https://api.github.com' || !GH_TOKEN || !process.argv[2]) {
  throw new Error('Release requires GitHub.com Actions repository, token, and artifact directory')
}

checkReadme(GITHUB_REPOSITORY)

const commit = execFileSync('git', ['rev-parse', 'HEAD'], { encoding: 'utf8' }).trim()
const marker = `<!-- sshtool-release-commit: ${commit} -->`
const title = `${productName} ${tag}`
const changelog = readFileSync(new URL('../CHANGELOG.md', import.meta.url), 'utf8').split(/\r?\n/)
const sectionStart = changelog.findIndex(line => line === `## ${version}` || line.startsWith(`## ${version} `))
if (sectionStart < 0) throw new Error(`CHANGELOG.md is missing a section for ${tag}`)
const sectionEnd = changelog.findIndex((line, index) => index > sectionStart && line.startsWith('## '))
const notes = changelog.slice(sectionStart + 1, sectionEnd === -1 ? undefined : sectionEnd).join('\n').trim()
if (!notes) throw new Error(`CHANGELOG.md has no release notes for ${tag}`)
const platformNotes = [
  '### 下载与运行',
  '',
  '- Windows x64 使用系统 WebView2 Evergreen Runtime。',
  '- macOS 版适用于 Apple Silicon。解压后打开应用。',
  '- Linux x64 需要 GTK 4 和 WebKitGTK 6.0。',
].join('\n')

const directory = process.argv[2]
const entries = readdirSync(directory, { withFileTypes: true })
if (entries.length !== names.length || entries.some(entry => !entry.isFile() || !names.includes(entry.name))) {
  throw new Error(`Expected exactly these desktop packages: ${names.join(', ')}`)
}
const packages = new Map(names.map(name => {
  const path = join(directory, name)
  const size = statSync(path).size
  if (!size) throw new Error(`Empty desktop package: ${name}`)
  return [name, { path, size, digest: `sha256:${hash('sha256', readFileSync(path))}` }]
}))

async function request(url, method = 'GET', body, contentType = 'application/json', allowNotFound = false) {
  const response = await fetch(url, {
    method,
    headers: {
      accept: 'application/vnd.github+json',
      authorization: `Bearer ${GH_TOKEN}`,
      'content-type': contentType,
      'x-github-api-version': '2022-11-28',
    },
    redirect: 'error',
    body,
  })
  if (allowNotFound && response.status === 404) return null
  if (!response.ok) {
    throw Object.assign(new Error(`GitHub ${method} ${new URL(url).pathname} failed (${response.status}): ${await response.text()}`), { status: response.status })
  }
  return response.status === 204 ? null : response.json()
}

function api(path, method, data, allowNotFound = false) {
  return request(`${GITHUB_API_URL}/repos/${GITHUB_REPOSITORY}${path}`, method, JSON.stringify(data), 'application/json', allowNotFound)
}

async function getTag() {
  const ref = await api(`/git/ref/tags/${tag}`, 'GET', undefined, true)
  if (!ref) return null
  let { object } = ref
  while (object.type === 'tag') {
    const annotated = await api(`/git/tags/${object.sha}`)
    object = annotated.object
  }
  return object
}

async function checkTag() {
  const object = await getTag()
  if (object?.type !== 'commit' || object.sha !== commit) {
    throw new Error(`The remote ${tag} tag does not point at the tested commit`)
  }
}

async function isMainTip() {
  const { object } = await api('/git/ref/heads/main')
  return object.type === 'commit' && object.sha === commit
}

async function createTag() {
  if (!await isMainTip()) {
    console.log(`The tested commit is no longer the tip of main. Skipping ${tag}.`)
    return false
  }
  try {
    await api('/git/refs', 'POST', { ref: tagRef, sha: commit })
  } catch (error) {
    if (![409, 422].includes(error.status)) throw error
    const existing = await getTag()
    if (!existing) throw error
    if (existing.type !== 'commit' || existing.sha !== commit) {
      console.log(`${tag} was created for another commit. Skipping publication.`)
      return false
    }
  }
  await checkTag()
  return true
}

async function shouldMakeLatest() {
  if (!fromMain) return true
  if (!await isMainTip()) return false
  const latest = await api('/releases/latest', 'GET', undefined, true)
  const existing = latest?.tag_name?.slice(1)
  if (!latest?.tag_name?.startsWith('v') || !versionPattern.test(existing)) return true
  const current = version.split('.').map(Number)
  const previous = existing.split('.').map(Number)
  for (let index = 0; index < 4; index++) {
    const difference = (current[index] ?? 0) - (previous[index] ?? 0)
    if (difference !== 0) return difference > 0
  }
  return true
}

async function findRelease() {
  // The release list includes drafts for callers with write access.
  for (let page = 1; ; page++) {
    const releases = await api(`/releases?per_page=100&page=${page}`)
    const release = releases.find(item => item.tag_name === tag)
    if (release || releases.length < 100) return release
  }
}

function checkOwnership(release) {
  if (!release.body?.includes(marker)) {
    throw new Error(`${tag} already has a release outside this workflow. Its assets were left untouched.`)
  }
}

function checkAssets(assets, exactBytes) {
  if (assets.length !== packages.size || assets.some(asset => {
    const expected = packages.get(asset.name)
    return !expected || asset.state !== 'uploaded' || !asset.size ||
      (exactBytes && (asset.size !== expected.size || asset.digest !== expected.digest))
  })) throw new Error(`${tag} does not have the three verified desktop packages`)
}

async function publish() {
  const object = await getTag()
  const matches = object?.type === 'commit' && object.sha === commit
  if (!matches && (object || !fromMain)) {
    if (!fromMain) throw new Error(`The remote ${tag} tag does not point at the tested commit`)
    console.log(`${tag} already belongs to another release commit. Skipping publication.`)
    return
  }
  let release = await findRelease()
  if (release) checkOwnership(release)
  if (!matches && !await createTag()) return
  if (release) {
    if (!release.draft) {
      checkAssets(release.assets, false)
      console.log(`${tag} was already published with all three desktop packages`)
      return
    }
  } else {
    release = await api('/releases', 'POST', {
      tag_name: tag,
      target_commitish: commit,
      name: title,
      body: `${notes}\n\n${platformNotes}\n\n${marker}`,
      draft: true,
    })
  }

  const releasePath = `/releases/${release.id}`
  if (release.assets.some(asset => !packages.has(asset.name))) {
    throw new Error(`${tag} draft contains unexpected assets`)
  }
  for (const [name, asset] of packages) {
    const existing = release.assets.find(item => item.name === name)
    if (existing?.state === 'uploaded' && existing.size === asset.size && existing.digest === asset.digest) continue
    if (existing) {
      // A retry can encounter an incomplete upload or a rebuilt package.
      const current = await api(releasePath)
      checkOwnership(current)
      if (!current.draft) throw new Error(`${tag} was published during upload`)
      await api(`/releases/assets/${existing.id}`, 'DELETE')
    }
    const upload = new URL(`https://uploads.github.com/repos/${GITHUB_REPOSITORY}${releasePath}/assets`)
    upload.searchParams.set('name', name)
    await request(upload, 'POST', readFileSync(asset.path), 'application/octet-stream')
    console.log(`Uploaded ${name}`)
  }

  const complete = await api(releasePath)
  checkOwnership(complete)
  checkAssets(complete.assets, true)
  if (!complete.draft) return
  await checkTag()
  const makeLatest = await shouldMakeLatest()
  const published = await api(releasePath, 'PATCH', { draft: false, make_latest: String(makeLatest) })
  if (published.draft) throw new Error(`${tag} is still a draft`)
  if (makeLatest) {
    const latest = await api('/releases/latest')
    if (latest.id !== published.id || latest.tag_name !== tag) {
      throw new Error(`${tag} was published but GitHub Latest points to ${latest.tag_name}`)
    }
  }
  console.log(`Published ${published.html_url}`)
}

await publish()
