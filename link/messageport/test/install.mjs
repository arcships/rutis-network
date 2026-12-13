import { execFile } from 'node:child_process'
import { copyFile, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { promisify } from 'node:util'

const exec = promisify(execFile)

// Exercise only the installed public entries, including their declaration files.
export async function install(t) {
  const cwd = await mkdtemp(join(tmpdir(), 'rutis-page-'))
  t.after(() => rm(cwd, { recursive: true, force: true }))
  await writeFile(join(cwd, 'package.json'), JSON.stringify({ private: true, type: 'module' }))
  // A release keeps exactly the tarballs installed by this test.
  const destination = process.env.MESSAGEPORT_PACK_DIR ?? cwd
  const archives = []
  for (const dir of ['../../page/', '../']) {
    const { stdout } = await exec('npm', ['pack', '--json', '--pack-destination', destination], {
      cwd: new URL(dir, import.meta.url),
    })
    archives.push(join(destination, JSON.parse(stdout)[0].filename))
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
  return { cwd, ...(await import(pathToFileURL(join(cwd, 'consumer.js')))) }
}
