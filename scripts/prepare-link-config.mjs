import { readFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'

const serviceFields = new Map([
  ['go:link-websocket-dial', ['credentialService']],
  ['go:link-websocket-listen', ['credentialService']],
  ['go:link-tailscale', ['credentialService']],
  ['go:link-libp2p', ['credentialService']],
  ['go:link-cloudflared', ['credentialService', 'tcpService']],
  ['go:link-grpc', ['credentialService']],
  ['go:link-rcp', ['credentialService', 'tlsService']],
  ['go:link-quic-dial', ['credentialService']],
  ['go:link-quic-listen', ['credentialService']],
  ['go:link-tcp-dial', ['credentialService']],
  ['go:link-tcp-listen', ['credentialService']],
  ['go:link-tcp-attach', ['controlService', 'controlReceiver']],
  ['go:link-webrtc', ['signalingService']],
  ['go:tcp-offer-source', ['listener']],
  ['go:peer-group', ['source']],
  ['go:discover-mdns', ['offers.source']],
  ['go:tcp-offer-dial', ['discovery', 'dialer']],
  ['go:link-ssh-signer', ['controlService', 'signerService']],
])
const sshRows = new Set(['go:link-ssh-dial', 'go:link-ssh-listen', 'go:link-ssh-tunnel'])

export function prepareLinkConfig(manifest, check = false) {
  if (manifest === null || typeof manifest !== 'object' || Array.isArray(manifest))
    throw Error('manifest must be a JSON object')
  const result = structuredClone(manifest)
  const diagnostics = []
  function visit(rows, inherited = {}) {
    const attachments = []
    for (const [index, row] of rows.entries()) {
      const labels = { ...inherited, ...row.isolate }
      if (row.group && Array.isArray(row.config)) {
        visit(row.config, labels)
        continue
      }
      if (!serviceFields.has(row.name) && !sshRows.has(row.name)) continue
      const config = row.config ?? {}
      const where = row.id ?? row.name + ' at row ' + index
      if (
        row.inject != null &&
        (!Array.isArray(row.inject) || row.inject.some((name) => typeof name !== 'string'))
      ) {
        throw Error(where + ': inject must be an array of service names')
      }
      if (!row.id) throw Error(where + ': the host requires a row id')
      const inject = new Set(row.inject ?? [])
      function requireService(field, name) {
        if (name == null || name === '') return
        if (typeof name !== 'string') throw Error(where + ': ' + field + ' must be a service name')
        if (inject.has(name)) return
        if (check) diagnostics.push(where + ': ' + field + ' requires inject ' + JSON.stringify(name))
        inject.add(name)
      }
      for (const field of serviceFields.get(row.name) ?? []) {
        const name = field.split('.').reduce((value, key) => value?.[key], config)
        requireService(field, name)
      }
      if (sshRows.has(row.name)) {
        for (const [profile, options] of Object.entries(config.profiles ?? {})) {
          const name = options.signerService
          if (!name) continue
          const control = config.controlService
          if (!control) {
            if (profile === config.profile) requireService('profiles.' + profile + '.signerService', name)
            continue
          }
          // A private group label is shared by its children. A private row label is not.
          const services = [control, name]
          if (
            !services.every(
              (key) =>
                (typeof labels[key] === 'string' && labels[key].length) ||
                (inherited[key] === true && row.isolate?.[key] === undefined),
            )
          ) {
            diagnostics.push(
              where +
                ': profiles.' +
                profile +
                '.signerService requires shared isolate labels for ' +
                control +
                ' and ' +
                name,
            )
            continue
          }
          const matches = (other) =>
            !!other.id &&
            other.name === 'go:link-ssh-signer' &&
            other.config?.controlService === control &&
            other.config?.signerService === name &&
            services.every((key) => other.isolate?.[key] !== true) &&
            (other.isolate?.[control] ?? inherited[control]) === labels[control] &&
            (other.isolate?.[name] ?? inherited[name]) === labels[name]
          if (!rows.some(matches) && !attachments.some(matches)) {
            if (check)
              diagnostics.push(
                where + ': use a go:link-ssh-signer row for ' + name + ' or expand this manifest',
              )
            const id = row.id + '-signer-' + encodeURIComponent(name)
            if (rows.some((other) => other.id === id))
              throw Error(where + ': attachment id already in use: ' + id)
            attachments.push({
              id,
              name: 'go:link-ssh-signer',
              inject: [control, name],
              isolate: Object.fromEntries(
                services.filter((key) => typeof labels[key] === 'string').map((key) => [key, labels[key]]),
              ),
              config: { controlService: control, signerService: name },
            })
          }
          if (inject.delete(name) && check)
            diagnostics.push(where + ': move ' + name + ' from transport inject to its signer row')
        }
      }
      if (inject.size || row.inject) row.inject = [...inject]
    }
    rows.push(...attachments)
  }
  if (result.rows !== undefined) {
    if (!Array.isArray(result.rows)) throw Error('rows must be an array')
    visit(result.rows)
  }
  if (diagnostics.length) throw Error(diagnostics.join('\n'))
  return result
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const [option, file, ...extra] = process.argv.slice(2)
  try {
    if (!['--check', '--expand'].includes(option) || !file || extra.length)
      throw Error('usage: node scripts/prepare-link-config.mjs --check|--expand rutis.json')
    const result = prepareLinkConfig(JSON.parse(readFileSync(file, 'utf8')), option === '--check')
    if (option === '--expand') console.log(JSON.stringify(result, null, 2))
  } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}
