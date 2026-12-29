/**
 * @template {keyof HTMLElementTagNameMap} Tag
 * @param {string} id
 * @param {Tag} [tag]
 * @returns {HTMLElementTagNameMap[Tag]}
 */
export function byId(id, tag) {
  const element = document.getElementById(id);
  if (!element) throw new Error(`Missing template element #${id}`);
  if (tag && element.localName !== tag) throw new Error(`Expected <${tag}> for #${id}`);
  return /** @type {HTMLElementTagNameMap[Tag]} */ (element);
}

/** @typedef {Record<string, string | number | boolean | null | undefined>} Attributes */
/**
 * @template {keyof HTMLElementTagNameMap} Tag
 * @param {Tag} tag
 * @param {{className?: string, text?: string | number | null, attrs?: Attributes, dataset?: Attributes} | null} [options]
 * @param {Array<Node | null>} [children]
 */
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

/** @param {HTMLElement} el @param {string | null | undefined} message */
export function setAlert(el, message) {
  el.replaceChildren();
  if (!message) {
    el.hidden = true;
    return;
  }
  el.appendChild(createEl("p", { className: "alert-text", text: message }));
  el.hidden = false;
}

/** @param {HTMLElement} group @param {string} key @param {() => void} edit */
export function bindChoice(group, key, edit) {
  /** @type {Map<string, HTMLButtonElement>} */
  const choices = new Map();
  for (const button of group.querySelectorAll("button")) {
    const value = button.dataset[key];
    if (!value || choices.has(value)) throw new Error(`Invalid ${key} choice in #${group.id}`);
    choices.set(value, button);
  }
  /** @param {string} value */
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
    /** @param {string} value */
    label: value => choices.get(value)?.textContent ?? value,
    get value() {
      for (const [value, button] of choices) {
        if (button.getAttribute("aria-pressed") === "true") return value;
      }
      throw new Error(`No ${key} choice selected in #${group.id}`);
    },
  };
}
