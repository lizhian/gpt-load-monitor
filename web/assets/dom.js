/**
 * @template {keyof HTMLElementTagNameMap} Tag
 * @param {string} id
 * @param {Tag} [tag]
 * @returns {HTMLElementTagNameMap[Tag]}
 */
export function byId(id, tag) {
  const element = document.getElementById(id);
  if (tag && element?.localName !== tag) throw new Error(`Expected <${tag}> for #${id}`);
  return /** @type {HTMLElementTagNameMap[Tag]} */ (element);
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
  el.replaceChildren();
  if (!message) {
    el.hidden = true;
    return;
  }
  el.appendChild(createEl("p", { className: "alert-text", text: message }));
  el.hidden = false;
}

export function bindChoice(group, key, edit) {
  const buttons = [...group.querySelectorAll("button")];
  const choices = new Map(buttons.map(button => [button.dataset[key], button]));
  function select(value) {
    for (const [name, button] of choices) button.setAttribute("aria-pressed", String(name === value));
  }
  for (const [value, button] of choices) {
    button.addEventListener("click", () => {
      if (button.getAttribute("aria-pressed") === "true") return;
      select(value);
      edit();
    });
  }
  return {
    select,
    label: value => choices.get(value)?.textContent,
    get value() { return buttons.find(button => button.getAttribute("aria-pressed") === "true").dataset[key]; },
  };
}
