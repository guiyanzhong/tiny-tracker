// tiny-tracker client interactions: paste/drop image staging + upload.
// Kept in a real file (not embedded in Python) because escaping hell is where
// embedded-JS maintainability goes to die. No framework, no build chain.

// stagedFiles: files collected before the ticket exists or before comment submit.
// Each entry: {file, dataUrl, el} rendered as a thumbnail chip in the dropzone.
function makeDropzone(zone, staging) {
  function addFiles(files) {
    for (const f of files) {
      if (!f.type.startsWith('image/') && staging.imagesOnly) continue;
      const item = { file: f, name: f.name || ('pasted-' + Date.now() + '.png') };
      const rd = new FileReader();
      rd.onload = () => {
        item.dataUrl = rd.result;
        renderChips();
      };
      rd.readAsDataURL(f);
      staging.items.push(item);
    }
  }
  function renderChips() {
    zone.querySelectorAll('.chip').forEach(e => e.remove());
    staging.items.forEach((item, i) => {
      const chip = document.createElement('span');
      chip.className = 'chip';
      chip.style.cssText = 'display:inline-block;position:relative;margin:3px;vertical-align:top';
      const img = document.createElement('img');
      img.src = item.dataUrl || '';
      img.style.cssText = 'max-height:64px;max-width:120px;border:1px solid #d1d5db;border-radius:4px';
      const x = document.createElement('button');
      x.textContent = '×';
      x.type = 'button';
      x.style.cssText = 'position:absolute;top:-6px;right:-6px;background:#b91c1c;color:#fff;border:none;border-radius:50%;width:18px;height:18px;font-size:12px;padding:0;line-height:1;cursor:pointer';
      x.onclick = () => { staging.items.splice(i, 1); renderChips(); };
      chip.appendChild(img); chip.appendChild(x);
      zone.appendChild(chip);
    });
  }
  // paste anywhere inside the zone's form
  zone.addEventListener('paste', ev => {
    const files = [...(ev.clipboardData?.files || [])];
    if (files.length) { ev.preventDefault(); addFiles(files); }
  });
  zone.addEventListener('dragover', ev => ev.preventDefault());
  zone.addEventListener('drop', ev => {
    ev.preventDefault();
    addFiles([...(ev.dataTransfer?.files || [])]);
  });
  return { addFiles };
}

// upload staged files one by one to a ticket, then run done()
// identity rides the tt_token cookie — the server derives the actor
async function uploadStaged(staging, ticketId, done) {
  for (const item of staging.items) {
    const resp = await fetch(`/api/tickets/${ticketId}/attachments?name=${encodeURIComponent(item.name)}`, {
      method: 'POST',
      headers: { 'Content-Type': item.file.type || 'application/octet-stream' },
      body: item.file,
    });
    if (!resp.ok) {
      alert('upload failed: ' + item.name);
      return;
    }
  }
  done();
}

// ---------- meeting chat: live thread + send without a page reload ----------

// The whole ticket page is the poll unit: fetch it, parse with DOMParser and
// append only bubble-rows the client has not seen yet. Events are append-only,
// so "rows past the current count" is exactly the new ones — one renderer
// (the Go template) stays the single source of truth for bubble markup.
// Returns { refresh } so the composer can pull its own message back in.
function startChatThread(ticketId) {
  const log = document.getElementById('chatLog');
  const form = document.getElementById('chatForm');
  const countPill = document.getElementById('chatCount');
  const jump = document.getElementById('chatJump');
  if (!log || !form) return { refresh: () => {} };
  const ta = form.querySelector('textarea');
  const btn = form.querySelector('button[type="submit"]');

  const nearBottom = () =>
    window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 120;
  const toBottom = () => window.scrollTo(0, document.documentElement.scrollHeight);

  let busy = false;
  async function refresh() {
    if (busy) return;
    busy = true;
    try {
      const resp = await fetch(location.pathname, { credentials: 'same-origin' });
      if (!resp.ok) return;
      const doc = new DOMParser().parseFromString(await resp.text(), 'text/html');
      const fresh = doc.querySelectorAll('#chatLog .bubble-row');
      const seen = log.querySelectorAll('.bubble-row').length;
      if (fresh.length <= seen) return;
      const stick = nearBottom();
      for (let i = seen; i < fresh.length; i++) log.appendChild(document.importNode(fresh[i], true));
      if (countPill) countPill.textContent = String(fresh.length);
      if (stick) toBottom(); else if (jump) jump.hidden = false;
    } catch (e) {
      // offline or mid-restart: the next tick simply tries again
    } finally {
      busy = false;
    }
  }

  // Enter sends, Shift+Enter breaks the line; isComposing keeps the IME's
  // candidate-confirm key from sending half-typed Chinese
  ta.addEventListener('keydown', ev => {
    if (ev.key === 'Enter' && !ev.shiftKey && !ev.isComposing) {
      ev.preventDefault();
      form.requestSubmit();
    }
  });
  ta.addEventListener('input', () => {
    ta.style.height = 'auto';
    ta.style.height = Math.min(ta.scrollHeight, 160) + 'px';
  });

  form.addEventListener('submit', async ev => {
    ev.preventDefault();
    const text = ta.value.trim();
    if (!text) return;
    btn.disabled = true;
    try {
      const resp = await fetch(`/api/tickets/${ticketId}/comment`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ text }),
      });
      if (!resp.ok) {
        const err = await resp.json().catch(() => ({}));
        alert('send failed: ' + (err.error || resp.status));
        return;
      }
      ta.value = '';
      ta.style.height = '';
      await refresh();
      toBottom();
    } catch (e) {
      alert('send failed — check the connection and try again');
    } finally {
      btn.disabled = false;
      ta.focus();
    }
  });

  if (jump) {
    jump.addEventListener('click', () => { jump.hidden = true; toBottom(); });
    window.addEventListener('scroll', () => {
      if (!jump.hidden && nearBottom()) jump.hidden = true;
    }, { passive: true });
  }

  const tick = () => {
    if (document.hidden) { setTimeout(tick, 3000); return; }
    refresh().finally(() => setTimeout(tick, 3000));
  };
  document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
  setTimeout(tick, 3000);
  toBottom();

  return { refresh };
}

