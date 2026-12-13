import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { once } from 'node:events'
import { copyFile, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { promisify } from 'node:util'
import { chromium } from 'playwright'

const exec = promisify(execFile)

// Exercise only the installed public entries, including their declaration files.
async function install(t) {
  const cwd = await mkdtemp(join(tmpdir(), 'rutis-page-'))
  t.after(() => rm(cwd, { recursive: true, force: true }))
  await writeFile(join(cwd, 'package.json'), JSON.stringify({ private: true, type: 'module' }))
  const archives = []
  for (const dir of ['../../page/', '../']) {
    const { stdout } = await exec('npm', ['pack', '--json', '--pack-destination', cwd], {
      cwd: new URL(dir, import.meta.url),
    })
    archives.push(join(cwd, JSON.parse(stdout)[0].filename))
  }
  await exec('npm', ['install', '--offline', '--ignore-scripts', '--no-audit', '--no-fund', ...archives], {
    cwd,
  })
  await copyFile(new URL('consumer.ts', import.meta.url), join(cwd, 'consumer.ts'))
  await exec(
    process.execPath,
    [
      fileURLToPath(import.meta.resolve('typescript/bin/tsc')),
      '--strict',
      '--module',
      'NodeNext',
      '--target',
      'ES2022',
      'consumer.ts',
    ],
    { cwd },
  )
  return import(pathToFileURL(join(cwd, 'consumer.js')))
}

test(
  'Worker and iframe run the same RPC service across separate port lifetimes',
  { timeout: 40000 },
  async (t) => {
    const { pageModule, portModule } = await install(t)
    const files = new Map([
      ['/endpoint.mjs', pageModule],
      ['/port.mjs', portModule],
      ['/peer.mjs', new URL('browser/peer.mjs', import.meta.url)],
      ['/child.mjs', new URL('browser/child.mjs', import.meta.url)],
    ])
    const server = createServer(async (req, res) => {
      const file = files.get(req.url)
      if (file) {
        try {
          res.setHeader('Content-Type', 'text/javascript')
          res.end(await readFile(file))
        } catch {
          res.writeHead(404)
          res.end()
        }
      } else {
        res.setHeader('Content-Type', 'text/html')
        res.end(
          req.url === '/child'
            ? '<script type="module" src="/child.mjs"></script>'
            : '<title>MessagePort host</title>',
        )
      }
    })
    server.listen(0, '127.0.0.1')
    await once(server, 'listening')
    t.after(() => server.close())
    const browser = await chromium.launch()
    t.after(() => browser.close())
    const page = await browser.newPage()
    await page.goto('http://127.0.0.1:' + server.address().port)
    const result = await page.evaluate(async () => {
      const { mount } = await import('/peer.mjs')
      const worker = new Worker('/child.mjs', { type: 'module' })
      const frame = document.createElement('iframe')
      async function loadFrame() {
        const loaded = new Promise((resolve) => frame.addEventListener('load', resolve, { once: true }))
        frame.src = '/child'
        if (!frame.isConnected) document.body.append(frame)
        await loaded
      }
      async function connect(id, deliver, { port1, port2 } = new MessageChannel()) {
        const mounted = mount('host' + id, port1)
        deliver(port2)
        await mounted.link.ready
        while (
          !mounted.endpoint.remoteServices().includes(id) ||
          !(await mounted.endpoint.call(id, 'knows', 'host' + id))
        ) {
          await new Promise((resolve) => setTimeout(resolve, 10))
        }
        return mounted
      }
      const a = await connect('worker', (port) => worker.postMessage('worker', [port]))
      await loadFrame()
      const old = new MessageChannel()
      // Hold an actual response at the port until after this document is replaced.
      let delayed
      old.port1.addEventListener('message', (event) => {
        if (delayed && typeof event.data !== 'string') {
          event.stopImmediatePropagation()
          delayed.resolve(event.data)
        }
      })
      const sendToFrame = (port) => frame.contentWindow.postMessage('frame', location.origin, [port])
      const b = await connect('frame', sendToFrame, old)
      const disposed = Promise.withResolvers()
      frame.addEventListener('load', () => disposed.resolve(b.link.close()), { once: true })
      const check = (p, id) =>
        Promise.all([
          p.endpoint.call(id, 'echo', 'out'),
          p.endpoint.call(id, 'roundTrip', 'host' + id, 'back'),
        ])
      const first = await Promise.all([check(a, 'worker'), check(b, 'frame')])
      const stale = b.endpoint.captureCall()
      delayed = Promise.withResolvers()
      const inFlight = stale('frame', 'echo', 'in-flight').then(
        () => false,
        () => true,
      )
      const oldResponse = await delayed.promise
      delayed = undefined
      await loadFrame()
      await disposed.promise
      // The received buffers on this same-origin port belong to the new iframe's realm.
      const fresh = await connect('frame', sendToFrame, new frame.contentWindow.MessageChannel())
      const receivedBefore = [b.counts.received, fresh.counts.received]
      old.port1.dispatchEvent(new MessageEvent('message', { data: oldResponse }))
      await Promise.resolve()
      const lateIgnored =
        b.counts.received === receivedBefore[0] && fresh.counts.received === receivedBefore[1]
      const oldRejected = await stale('frame', 'echo', 'late').then(
        () => false,
        () => true,
      )
      const second = await Promise.all([check(a, 'worker'), check(fresh, 'frame')])
      await Promise.all([a.link.close(), fresh.link.close()])
      worker.terminate()
      return {
        first,
        second,
        oldRejected,
        inFlightRejected: await inFlight,
        oldEnds: b.counts.ended,
        lateIgnored,
      }
    })
    const pairs = [
      ['worker/out', 'hostworker/back'],
      ['frame/out', 'hostframe/back'],
    ]
    assert.deepEqual(result, {
      first: pairs,
      second: pairs,
      oldRejected: true,
      inFlightRejected: true,
      oldEnds: 1,
      lateIgnored: true,
    })
  },
)
