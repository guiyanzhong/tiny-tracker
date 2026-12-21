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
