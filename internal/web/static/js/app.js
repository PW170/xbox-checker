let es = null;
let logCount = 0;

document.addEventListener('DOMContentLoaded', () => {
  refreshFiles();
});

function refreshFiles() {
  fetch('/api/files')
    .then(r => r.json())
    .then(data => {
      document.getElementById('statAccounts').textContent = data.has_acc ? 'Ready' : '0';
      document.getElementById('fileAcc').textContent = data.has_acc ? 'Ready' : 'Missing';
      document.getElementById('fileAcc').className = 'file-status' + (data.has_acc ? ' ready' : ' missing');

      document.getElementById('statCodes').textContent = data.has_codes ? 'Ready' : '0';
      document.getElementById('fileCodes').textContent = data.has_codes ? 'Ready' : 'Missing';
      document.getElementById('fileCodes').className = 'file-status' + (data.has_codes ? ' ready' : ' missing');

      document.getElementById('fileProxies').textContent = data.has_proxies ? 'Ready' : 'Missing';
      document.getElementById('fileProxies').className = 'file-status' + (data.has_proxies ? ' ready' : ' missing');

      document.getElementById('statCookies').textContent = data.has_cookies || 0;
      document.getElementById('fileCookies').textContent = (data.has_cookies || 0) + ' file(s)';
    })
    .catch(() => {});
}

function uploadFile(input, type) {
  if (!input.files.length) return;
  const form = new FormData();
  form.append('file', input.files[0]);
  fetch('/api/upload/' + type, { method: 'POST', body: form })
    .then(() => { refreshFiles(); addLog('info', 'Uploaded ' + type + '/'); })
    .catch(() => addLog('error', 'Upload failed'));
  input.value = '';
}

function uploadCookie(input) {
  if (!input.files.length) return;
  let done = 0;
  for (const f of input.files) {
    const form = new FormData();
    form.append('file', f);
    form.append('name', f.name);
    fetch('/api/upload/cookie', { method: 'POST', body: form })
      .then(() => { done++; if (done === input.files.length) { refreshFiles(); addLog('info', 'Uploaded ' + done + ' cookie file(s)'); }})
      .catch(() => addLog('error', 'Cookie upload failed'));
  }
  input.value = '';
}

function uploadAsset(input, name) {
  if (!input.files.length) return;
  const form = new FormData();
  form.append('file', input.files[0]);
  form.append('name', name);
  fetch('/api/upload/assets', { method: 'POST', body: form })
    .then(() => { addLog('info', 'Uploaded ' + name + ' — refresh to see changes'); })
    .catch(() => addLog('error', 'Upload failed'));
  input.value = '';
}

function startRun() {
  document.getElementById('btnRun').disabled = true;
  document.getElementById('btnStop').disabled = false;
  setStatus('running');
  document.getElementById('logOutput').innerHTML = '';
  logCount = 0;
  document.getElementById('resultsCard').style.display = 'none';
  document.getElementById('statFound').textContent = '…';

  const threads = document.getElementById('threads').value;
  const minDelay = document.getElementById('minDelay').value;
  const maxDelay = document.getElementById('maxDelay').value;

  fetch('/api/run', {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
    body: 'threads=' + threads + '&min_delay=' + minDelay + '&max_delay=' + maxDelay
  }).then(r => r.json()).then(data => {
    if (data.status === 'already_running') {
      addLog('warn', 'Already running');
      return;
    }
    connectSSE();
  }).catch(() => addLog('error', 'Failed to start'));
}

function stopRun() {
  fetch('/api/stop', { method: 'POST' })
    .then(() => { addLog('info', 'Stopping…'); })
    .catch(() => {});
}

function connectSSE() {
  if (es) { es.close(); }
  es = new EventSource('/api/stream');

  es.addEventListener('done', () => {
    es.close();
    es = null;
    document.getElementById('btnRun').disabled = false;
    document.getElementById('btnStop').disabled = true;
    setStatus('idle');
    loadResults();
  });

  const events = ['info', 'error', 'warn', 'progress', 'valid', 'balance_code', 'redeemed', 'expired', 'invalid', 'rate_limited', 'done'];
  for (const evt of events) {
    es.addEventListener(evt, (e) => {
      try {
        const d = JSON.parse(e.data);
        addLog(evt, d.message || JSON.stringify(d));
      } catch {
        addLog('info', e.data);
      }
    });
  }

  es.onerror = () => {
    document.getElementById('btnRun').disabled = false;
    document.getElementById('btnStop').disabled = true;
    setStatus('idle');
  };
}

function addLog(type, msg) {
  const el = document.getElementById('logOutput');
  const line = document.createElement('div');
  line.className = 'log-line ' + (type === 'progress' ? 'info' : type);
  line.textContent = msg;
  el.appendChild(line);
  el.scrollTop = el.scrollHeight;
  logCount++;

  const foundMatch = msg.match(/(\d+) unique code/i);
  if (foundMatch) {
    document.getElementById('statFound').textContent = foundMatch[1];
  }
}

function clearLog() {
  document.getElementById('logOutput').innerHTML = '';
  logCount = 0;
}

function setStatus(s) {
  const badge = document.getElementById('statusBadge');
  badge.textContent = s === 'running' ? 'Running' : 'Idle';
  badge.className = 'status-badge' + (s === 'running' ? ' running' : '');
}

function loadResults() {
  fetch('/api/results')
    .then(r => r.json())
    .then(data => {
      const card = document.getElementById('resultsCard');
      card.style.display = 'block';
      const body = document.getElementById('resultsBody');

      let html = '';
      if (data.valid_codes_txt && data.valid_codes_txt.length) {
        html += '<div style="margin-bottom:8px"><strong>Valid Codes (' + data.valid_codes_txt.length + ')</strong></div>';
        html += '<pre>' + data.valid_codes_txt.join('\n') + '</pre>';
      } else {
        html += '<div style="color:var(--text-muted)">No valid codes found.</div>';
      }

      if (data.codes_txt && data.codes_txt.length) {
        html += '<div style="margin-top:12px;color:var(--text-muted);font-size:12px">Discovered: ' + data.codes_txt.length + ' codes</div>';
      }

      body.innerHTML = html;
    })
    .catch(() => {});
}

function downloadResults() {
  fetch('/api/results')
    .then(r => r.json())
    .then(data => {
      let text = '';
      if (data.valid_codes_txt && data.valid_codes_txt.length) {
        text += data.valid_codes_txt.join('\n');
      }
      if (!text) { text = 'No results'; }
      const blob = new Blob([text], { type: 'text/plain' });
      const a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      a.download = 'valid_codes.txt';
      a.click();
      URL.revokeObjectURL(a.href);
    });
}
