// Minimal loopback usbmuxd test peer for real idevice_id and iproxy.
// Only test UDIDs and one port are routed. The attached rutis hosts do TLS.
import { once } from 'node:events'
import { createConnection, createServer } from 'node:net'

function reply(socket, tag, fields) {
  const body = Buffer.from('<?xml version="1.0"?><plist version="1.0"><dict>' + fields + '</dict></plist>')
  const h = Buffer.alloc(16)
  for (const [i, v] of [16 + body.length, 1, 8, tag].entries()) h.writeUInt32LE(v, 4 * i)
  socket.write(Buffer.concat([h, body]))
}

function properties({ id, udid }) {
  return `<dict><key>DeviceID</key><integer>${id}</integer>
 <key>MessageType</key><string>Attached</string><key>Properties</key><dict>
 <key>DeviceID</key><integer>${id}</integer><key>ProductID</key><integer>4776</integer>
 <key>SerialNumber</key><string>${udid}</string><key>ConnectionType</key><string>USB</string>
 </dict></dict>`
}

export async function daemon(env, devicePort) {
  const devices = new Map()
  const sockets = new Set()
  const server = createServer((socket) => {
    sockets.add(socket)
    socket.on('error', () => socket.destroy())
    socket.on('close', () => sockets.delete(socket))
    let pending = Buffer.alloc(0)
    function read(bytes) {
      pending = Buffer.concat([pending, bytes])
      if (pending.length < 16) return
      const n = pending.readUInt32LE()
      if (n < 16 || n > 65536 || pending.readUInt32LE(8) !== 8) return socket.destroy()
      if (pending.length < n) return
      socket.off('data', read)
      const tag = pending.readUInt32LE(12)
      const request = pending.subarray(16, n).toString()
      if (request.includes('<string>ListDevices</string>')) {
        reply(
          socket,
          tag,
          '<key>DeviceList</key><array>' + [...devices.values()].map(properties).join('') + '</array>',
        )
        return socket.end()
      }
      if (!request.includes('<string>Connect</string>')) return socket.destroy()
      const id = Number(request.match(/<key>DeviceID<\/key>\s*<integer>(\d+)<\/integer>/)?.[1])
      const port = Number(request.match(/<key>PortNumber<\/key>\s*<integer>(\d+)<\/integer>/)?.[1])
      const device = devices.get(id)
      function result(code) {
        reply(
          socket,
          tag,
          '<key>MessageType</key><string>Result</string><key>Number</key><integer>' + code + '</integer>',
        )
      }
      if (!device?.target || port !== (((devicePort & 255) << 8) | (devicePort >> 8))) {
        result(3)
        return socket.end()
      }
      const backend = createConnection(device.target, '127.0.0.1')
      device.client = socket
      socket.on('close', () => backend.destroy())
      backend.on('error', () => socket.destroy())
      backend.on('connect', () => {
        result(0)
        socket.pipe(backend).pipe(socket)
      })
    }
    socket.on('data', read)
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  env.stops.push(async () => {
    for (const s of sockets) s.destroy()
    await new Promise((resolve) => server.close(resolve))
  })
  return { devices, address: '127.0.0.1:' + server.address().port }
}
