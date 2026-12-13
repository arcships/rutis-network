import assert from 'node:assert/strict'
import { once } from 'node:events'
import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { app, BrowserWindow, MessageChannelMain } from 'electron'
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

function createWindow() {
  const window = new BrowserWindow({
    show: false,
    webPreferences: {
      preload: fileURLToPath(new URL('preload.cjs', import.meta.url)),
      sandbox: true,
      contextIsolation: true,
      nodeIntegration: false,
    },
  })
  window.webContents.setWindowOpenHandler(() => ({ action: 'deny' }))
  window.webContents.on('will-navigate', (event) => event.preventDefault())
  return window
}

// Call after the expected document loads. Issue a new port on each navigation.
function deliver(contents, url, id, sessions) {
  const frame = contents.mainFrame
  if (frame.url !== url) throw Error('unexpected renderer')
  const { port1, port2 } = new MessageChannelMain()
  const link = attachMessagePort(port1, sessions)
  function navigation(event) {
    if (event.isMainFrame && !event.isSameDocument) close()
  }
  function close() {
    contents.off('did-start-navigation', navigation)
    contents.off('render-process-gone', close)
    contents.off('destroyed', close)
    port1.off('close', close)
    void link.close()
  }
  contents.on('did-start-navigation', navigation)
  contents.once('destroyed', close)
  contents.once('render-process-gone', close)
  port1.once('close', close)
  try {
    frame.postMessage('rutis-port', id, [port2])
  } catch (error) {
    close()
    port2.close()
    throw error
  }
  return { port: port1, link }
}

async function mount(window, url, id) {
  const contents = window.webContents
  assert.equal(
    await contents.executeJavaScript("typeof require === 'undefined' && typeof process === 'undefined'"),
    true,
  )
  const endpoint = createPageEndpoint('host')
  const entered = Promise.withResolvers()
  const blocked = Promise.withResolvers()
  endpoint.provide('host', {
    echo(value) {
      if (value === 'hold') {
        entered.resolve()
        return blocked.promise
      }
      return 'host/' + value
    },
  })
  const ended = Promise.withResolvers()
  const counts = { received: 0, ended: 0 }
  const { port, link } = deliver(contents, url, id, {
    open(far) {
      const near = endpoint.sessions.open(far)
      return {
        receive(bytes) {
          counts.received++
          near.receive(bytes)
        },
        end(reason) {
          counts.ended++
          near.end(reason)
          ended.resolve()
        },
      }
    },
  })
  await link.ready
  const until = Date.now() + 8000
  while (!endpoint.remoteServices().includes(id) || !(await endpoint.call(id, 'knows', 'host'))) {
    if (Date.now() > until) assert.fail('renderer did not announce ' + id)
    await delay(10)
  }
  const call = endpoint.captureCall()
  async function check() {
    assert.equal(await call(id, 'echo', 'out'), id + '/out')
    assert.equal(await call(id, 'roundTrip', 'host', 'back'), 'host/back')
  }
  return { check, call, port, counts, entered, blocked, ended: ended.promise }
}

async function run() {
  const files = new Map([
    ['/renderer.mjs', new URL('renderer.mjs', import.meta.url)],
    ['/peer.mjs', new URL('peer.mjs', import.meta.url)],
    ['/services.mjs', new URL('services.mjs', import.meta.url)],
    ['/endpoint.mjs', new URL(import.meta.resolve('@arcships/rutis-page-endpoint'))],
    ['/port.mjs', new URL(import.meta.resolve('@arcships/rutis-link-messageport'))],
  ])
  const server = createServer(async (req, res) => {
    res.setHeader('Content-Security-Policy', "default-src 'none'; script-src 'self'")
    if (req.url === '/') {
      res.setHeader('content-type', 'text/html')
      return res.end('<script type="module" src="/renderer.mjs"></script>')
    }
    const source = files.get(req.url)
    if (!source) return res.writeHead(404).end()
    res.setHeader('content-type', 'text/javascript')
    res.end(await readFile(source))
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const url = 'http://127.0.0.1:' + server.address().port + '/'
  const a = createWindow()
  const b = createWindow()
  await Promise.all([a.loadURL(url), b.loadURL(url)])
  assert.throws(() => deliver(a.webContents, url + 'other', 'a', {}), /unexpected renderer/)
  const old = await mount(a, url, 'a')
  const sibling = await mount(b, url, 'b')
  await Promise.all([old.check(), sibling.check()])
  const pending = assert.rejects(old.call('a', 'roundTrip', 'host', 'hold'))
  await old.entered.promise
  const loaded = once(a.webContents, 'did-finish-load')
  a.reload()
  await loaded
  await Promise.all([pending, old.ended])
  const fresh = await mount(a, url, 'a')
  await assert.rejects(old.call('a', 'echo', 'late'))
  assert.equal(old.counts.ended, 1)
  assert.equal(old.port.listenerCount('message'), 0)
  assert.equal(old.port.listenerCount('close'), 0)
  const received = [old.counts.received, fresh.counts.received]
  old.blocked.resolve('late')
  old.port.emit('message', { data: new ArrayBuffer(8), ports: [] })
  await Promise.resolve()
  assert.deepEqual([old.counts.received, fresh.counts.received], received)
  await Promise.all([fresh.check(), sibling.check()])
  a.destroy()
  await Promise.all([fresh.ended, sibling.check()])
  assert.equal(fresh.counts.ended, 1)
  assert.equal(sibling.counts.ended, 0)
  b.destroy()
  await sibling.ended
  assert.equal(sibling.counts.ended, 1)
  server.close()
  console.log('Electron ' + process.versions.electron + ' passed')
}

app.setPath('userData', process.cwd())
app.on('window-all-closed', () => {})
app
  .whenReady()
  .then(run)
  .then(
    () => app.exit(0),
    (error) => {
      console.error(error)
      app.exit(1)
    },
  )
