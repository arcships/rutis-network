import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { once } from 'node:events'
import test from 'node:test'
import { chromium } from '../../webrtc/web/node_modules/playwright/index.mjs'

test(
  'Worker and iframe run the same RPC service across separate port lifetimes',
  { timeout: 40000 },
  async (t) => {
    const files = new Map([
      ['/endpoint.mjs', new URL('../../webrtc/web/dist/link-webrtc.mjs', import.meta.url)],
      ['/port.mjs', new URL('../dist/port.js', import.meta.url)],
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
      async function connect(id, deliver) {
        const { port1, port2 } = new MessageChannel()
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
      const b = await connect('frame', (port) =>
        frame.contentWindow.postMessage('frame', location.origin, [port]),
      )
      const check = (p, id) =>
        Promise.all([
          p.endpoint.call(id, 'echo', 'out'),
          p.endpoint.call(id, 'roundTrip', 'host' + id, 'back'),
        ])
      const first = await Promise.all([check(a, 'worker'), check(b, 'frame')])
      const stale = b.endpoint.captureCall()
      await b.link.close()
      await loadFrame()
      const fresh = await connect('frame', (port) =>
        frame.contentWindow.postMessage('frame', location.origin, [port]),
      )
      const oldRejected = await stale('frame', 'echo', 'late').then(
        () => false,
        () => true,
      )
      const second = await Promise.all([check(a, 'worker'), check(fresh, 'frame')])
      await Promise.all([a.link.close(), fresh.link.close()])
      worker.terminate()
      return { first, second, oldRejected }
    })
    const pairs = [
      ['worker/out', 'hostworker/back'],
      ['frame/out', 'hostframe/back'],
    ]
    assert.deepEqual(result, { first: pairs, second: pairs, oldRejected: true })
  },
)
