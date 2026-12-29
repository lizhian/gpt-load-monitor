export function byId(id) {
  return document.getElementById(id);
}

export function clearChildren(el) {
  el?.replaceChildren();
}

export function createEl(tag, options, children) {
  const el = document.createElement(tag);
  if (options) {
    if (options.className) el.className = options.className;
    if (options.text != null) el.textContent = String(options.text);
    if (options.attrs) {
      for (const [k, v] of Object.entries(options.attrs)) {
        if (v != null) el.setAttribute(k, String(v));
      }
    }
    if (options.dataset) {
      for (const [k, v] of Object.entries(options.dataset)) {
        if (v != null) el.dataset[k] = String(v);
      }
    }
  }
  if (children) el.append(...children.filter(child => child != null));
  return el;
}

export function setAlert(el, message) {
  if (!el) return;
  clearChildren(el);
  if (!message) {
    el.hidden = true;
    return;
  }
  el.appendChild(createEl("p", { className: "alert-text", text: message }));
  el.hidden = false;
}
