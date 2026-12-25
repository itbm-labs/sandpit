// Temporary: starts a detached process that uploads the diagnosis folder,
// and a launch daemon that uploads the panic log after a restart of the Mac.
const { spawn, execSync } = require('child_process');
const fs = require('fs');
const path = require('path');
const tmp = path.join(process.env.HOME, 'vzdiag-up');
fs.mkdirSync(tmp, { recursive: true });
execSync('npm init -y >/dev/null && npm i --no-audit --no-fund @actions/artifact@2.3.2', { cwd: tmp, stdio: 'inherit' });
fs.writeFileSync(path.join(tmp, 'up.js'), `
const { DefaultArtifactClient } = require('@actions/artifact');
const { execFileSync } = require('child_process');
const c = new DefaultArtifactClient();
const [dir, name, one] = process.argv.slice(2);
(async () => {
  for (let i = 0; i < 400; i++) {
    let ok = false;
    try {
      const f = '/tmp/vzup-' + String(i).padStart(3, '0') + '.tgz';
      try { execFileSync('tar', ['-czf', f, '-C', dir, '.']); } catch (e) {}
      await c.uploadArtifact(name + '-' + String(i).padStart(3, '0'), [f], '/tmp', { retentionDays: 1 });
      require('fs').unlinkSync(f);
      ok = true;
    } catch (e) { console.log(String(e)); }
    if (one && ok && i > 1) return;
    await new Promise(r => setTimeout(r, 20000));
  }
})();
`);
const keep = {};
for (const [k, v] of Object.entries(process.env)) if (/^(ACTIONS_|GITHUB_|RUNNER_|HOME$|PATH$)/.test(k)) keep[k] = v;
fs.writeFileSync(path.join(tmp, 'env.json'), JSON.stringify(keep), { mode: 0o600 });
fs.writeFileSync(path.join(tmp, 'boot.js'), `
const fs = require('fs');
const { execSync } = require('child_process');
const os = require('os');
Object.assign(process.env, JSON.parse(fs.readFileSync('${tmp}/env.json')));
if (os.uptime() > 600 || !fs.existsSync('${tmp}/armed')) process.exit(0);
const d = '${tmp}/reboot'; fs.mkdirSync(d, { recursive: true });
try { execSync('sleep 20; last reboot | head > ' + d + '/last.txt; uptime >> ' + d + '/last.txt; cp -R /Library/Logs/DiagnosticReports ' + d + '/reports; sysctl kern.bootargs kern.version >> ' + d + '/last.txt; log show --last 12m --style compact --predicate "process == \\\\"kernel\\\\"" | tail -3000 > ' + d + '/kernel.txt', { shell: '/bin/bash' }); } catch (e) { console.log(String(e)); }
process.argv = [process.argv[0], 'up.js', d, '${process.env.INPUT_NAME}-reboot', 'one'];
require('./up.js');
`);
const plist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>Label</key><string>vzdiag.boot</string>
<key>ProgramArguments</key><array><string>${process.execPath}</string><string>${tmp}/boot.js</string></array>
<key>WorkingDirectory</key><string>${tmp}</string><key>RunAtLoad</key><true/>
<key>StandardOutPath</key><string>${tmp}/boot.log</string><key>StandardErrorPath</key><string>${tmp}/boot.log</string></dict></plist>`;
fs.writeFileSync(path.join(tmp, 'vzdiag.boot.plist'), plist);
execSync(`sudo cp ${tmp}/vzdiag.boot.plist /Library/LaunchDaemons/ && sudo chown root:wheel /Library/LaunchDaemons/vzdiag.boot.plist && sudo chmod 644 /Library/LaunchDaemons/vzdiag.boot.plist && plutil -lint /Library/LaunchDaemons/vzdiag.boot.plist && sudo launchctl bootstrap system /Library/LaunchDaemons/vzdiag.boot.plist; sleep 3; touch ${tmp}/armed; cat ${tmp}/boot.log; sudo pmset -a autorestart 1 || true; sudo systemsetup -setrestartfreeze on || true`, { stdio: 'inherit', shell: '/bin/bash' });
const out = fs.openSync(path.join(tmp, 'up.log'), 'a');
const env = { ...process.env, RUNNER_TRACKING_ID: '' };
spawn(process.execPath, ['up.js', process.env.INPUT_DIR, process.env.INPUT_NAME], { cwd: tmp, detached: true, stdio: ['ignore', out, out], env }).unref();
