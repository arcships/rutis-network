const { ipcRenderer } = require('electron')

// Hand the admitted document one port. Never expose ipcRenderer to page code.
if (process.isMainFrame && process.contextIsolated && process.sandboxed) {
  ipcRenderer.once('rutis-port', ({ ports }, id) => {
    window.postMessage({ type: 'rutis-port', id }, location.origin, ports)
  })
}
