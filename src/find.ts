// find.ts is the window's find bar. Cmd+F searches the text on screen, Enter
// and Shift+Enter step through the matches, Escape closes it. Matching is
// painted with the CSS Custom Highlight API, so the page's DOM, the editor's
// caret and an open composition stay untouched while a rewrite lands.
//
// The whole page is the search surface: with a dialog open the dialog is what
// the window shows, so the search follows it.

const ICONS = {
  prev: `<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M4 10l4-4 4 4"/></svg>`,
  next: `<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M4 6l4 4 4-4"/></svg>`,
  close: `<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M4.2 4.2l7.6 7.6M11.8 4.2l-7.6 7.6"/></svg>`,
};

const canPaint = typeof Highlight !== "undefined" && "highlights" in CSS;

let bar: HTMLDivElement | null = null;
let input: HTMLInputElement | null = null;
let countEl: HTMLElement | null = null;
let caseBtn: HTMLButtonElement | null = null;

let ranges: Range[] = [];
let active = -1;
let open = false;
let query = "";
let matchCase = false;
let lastFocus: HTMLElement | null = null;
let observer: MutationObserver | null = null;
let refreshTimer: number | undefined;

/** build creates the bar once. It lives outside #app and #modal-root so a
 * repaint of either never takes it along, and so it is never itself a match. */
function build(): void {
  if (bar) return;
  bar = document.createElement("div");
  bar.id = "findbar";
  bar.className = "findbar";
  bar.hidden = true;
  bar.setAttribute("role", "search");
  bar.innerHTML = `
    <input class="find-input" type="text" placeholder="在窗口中查找" aria-label="查找" spellcheck="false" autocomplete="off" />
    <span class="find-count" aria-live="polite"></span>
    <button class="find-btn" data-find="prev" title="上一个（⇧↩）" aria-label="上一个">${ICONS.prev}</button>
    <button class="find-btn" data-find="next" title="下一个（↩）" aria-label="下一个">${ICONS.next}</button>
    <button class="find-btn find-case" data-find="case" title="区分大小写" aria-label="区分大小写" aria-pressed="false">Aa</button>
    <button class="find-btn" data-find="close" title="关闭（Esc）" aria-label="关闭查找">${ICONS.close}</button>`;
  document.body.append(bar);

  input = bar.querySelector("input")!;
  countEl = bar.querySelector(".find-count")!;
  caseBtn = bar.querySelector<HTMLButtonElement>('[data-find="case"]')!;

  input.addEventListener("input", () => {
    query = input!.value;
    search(true);
  });
  input.addEventListener("keydown", (e) => {
    if (e.isComposing) return;
    if (e.key === "Enter") {
      e.preventDefault();
      e.stopPropagation();
      step(e.shiftKey);
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close();
    }
  });
  // Buttons act without taking the caret out of the field.
  bar.addEventListener("mousedown", (e) => {
    if ((e.target as Element).closest("button")) e.preventDefault();
  });
  bar.addEventListener("click", (e) => {
    const btn = (e.target as Element).closest<HTMLElement>("[data-find]");
    if (!btn) return;
    if (btn.dataset.find === "close") return close();
    if (btn.dataset.find === "prev") step(true);
    if (btn.dataset.find === "next") step(false);
    if (btn.dataset.find === "case") {
      matchCase = !matchCase;
      caseBtn!.classList.toggle("on", matchCase);
      caseBtn!.setAttribute("aria-pressed", String(matchCase));
      search(true);
    }
    input?.focus();
  });
}

/** scopeRoot is what the window currently shows: the open dialog, or the
 * document behind it. The find bar itself is never part of it. */
function scopeRoot(): HTMLElement {
  return (
    document.querySelector<HTMLElement>("#modal-root .modal") ??
    document.getElementById("app") ??
    document.body
  );
}

/** visible filters out text the window is not showing, such as the pane that
 * the split hides. */
function visible(el: Element): boolean {
  if (typeof el.checkVisibility === "function") return el.checkVisibility({ checkVisibilityCSS: true });
  return el.getClientRects().length > 0;
}

function escapeRe(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** collect returns the ranges of text that match, in reading order. A match
 * stays inside one text node, the same rule the framework's own find uses, so
 * a phrase split by markup keeps its parts separate. */
function collect(root: HTMLElement, text: string): Range[] {
  const out: Range[] = [];
  if (!text) return out;
  const re = new RegExp(escapeRe(text), matchCase ? "g" : "gi");
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
    acceptNode(node) {
      const el = node.parentElement;
      if (!el) return NodeFilter.FILTER_REJECT;
      if (/^(SCRIPT|STYLE|NOSCRIPT|TEMPLATE|TEXTAREA)$/.test(el.tagName)) return NodeFilter.FILTER_REJECT;
      if (el.closest(".findbar")) return NodeFilter.FILTER_REJECT;
      return visible(el) ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_REJECT;
    },
  });
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const value = node.nodeValue ?? "";
    re.lastIndex = 0;
    let m: RegExpExecArray | null;
    while ((m = re.exec(value))) {
      if (m[0].length === 0) {
        re.lastIndex++;
        continue;
      }
      const range = document.createRange();
      range.setStart(node, m.index);
      range.setEnd(node, m.index + m[0].length);
      out.push(range);
    }
  }
  return out;
}

function paint(): void {
  if (canPaint) {
    if (ranges.length) {
      CSS.highlights.set("find-match", new Highlight(...ranges));
      CSS.highlights.set("find-active", new Highlight(ranges[Math.max(active, 0)]!));
    } else {
      CSS.highlights.delete("find-match");
      CSS.highlights.delete("find-active");
    }
  } else if (ranges.length && active >= 0) {
    const sel = getSelection();
    sel?.removeAllRanges();
    sel?.addRange(ranges[active]!);
  } else {
    getSelection()?.removeAllRanges();
  }

  if (!bar || !countEl) return;
  bar.classList.toggle("miss", query !== "" && ranges.length === 0);
  countEl.textContent = query === "" ? "" : ranges.length ? `${active + 1}/${ranges.length}` : "无结果";
}

/** placeCaret puts the editor's caret on the line the highlighted match
 * shows, so closing the bar leaves the author where they were reading and
 * typing continues there instead of jumping back to an older caret. */
function placeCaret(editor: HTMLTextAreaElement, highlight: Element, range: Range): void {
  const prefix = document.createRange();
  prefix.setStart(highlight, 0);
  prefix.setEnd(range.startContainer, range.startOffset);
  const lines = editor.value.split("\n");
  const line = prefix.toString().split("\n").length - 1;
  let start = 0;
  for (let i = 0; i < line && i < lines.length; i++) start += lines[i]!.length + 1;
  const source = lines[line];
  if (source === undefined) return;
  const needle = range.toString();
  const at = source.toLowerCase().indexOf(needle.toLowerCase());
  if (at >= 0) start += at;
  editor.setSelectionRange(start, start + (at >= 0 ? needle.length : 0));
}

/** reveal brings a match into view inside every scrollable box it sits in.
 * The source pane is the one box with two scrollers over the same text: the
 * highlighted copy paints the words, the editor behind it owns the caret, so
 * both move together. */
function reveal(range: Range): void {
  const start = range.startContainer;
  let node: Element | null = start.nodeType === Node.ELEMENT_NODE ? (start as Element) : start.parentElement;
  while (node && node !== document.body) {
    const style = getComputedStyle(node);
    if (/(auto|scroll|overlay)/.test(style.overflowY) && node.scrollHeight > node.clientHeight + 1) {
      const rect = range.getBoundingClientRect();
      const box = node.getBoundingClientRect();
      const delta = rect.top - box.top - (node.clientHeight - rect.height) / 2;
      if (Math.abs(delta) > 1) node.scrollTop += delta;
      if (node.id === "highlight") {
        const editor = document.getElementById("editor") as HTMLTextAreaElement | null;
        if (editor) {
          editor.scrollTop = node.scrollTop;
          placeCaret(editor, node, range);
        }
      }
    }
    node = node.parentElement;
  }

  const rect = range.getBoundingClientRect();
  if (rect.bottom < 0 || rect.top > window.innerHeight) {
    const target = start.nodeType === Node.ELEMENT_NODE ? (start as Element) : start.parentElement;
    target?.scrollIntoView({ block: "center" });
  }
}

/** search starts over at the first match, which is what typing a query does. */
function search(revealActive: boolean): void {
  ranges = query ? collect(scopeRoot(), query) : [];
  active = ranges.length ? 0 : -1;
  paint();
  if (revealActive && active >= 0) reveal(ranges[active]!);
}

/** requery keeps the match the author is on when the page repaints under an
 * open bar, and never scrolls the page while they are typing elsewhere. */
function requery(): void {
  const previous = active;
  ranges = query ? collect(scopeRoot(), query) : [];
  active = ranges.length ? Math.min(Math.max(previous, 0), ranges.length - 1) : -1;
  paint();
}

function step(backward: boolean): void {
  if (!query) return;
  if (!ranges.length) {
    search(true);
    return;
  }
  active = (active + (backward ? ranges.length - 1 : 1)) % ranges.length;
  paint();
  reveal(ranges[active]!);
}

/** watch repaints from the app and from an opening dialog while the bar is
 * open, so the count and the highlights describe what is on screen. */
function watch(on: boolean): void {
  if (!on) {
    observer?.disconnect();
    observer = null;
    return;
  }
  if (observer) return;
  observer = new MutationObserver(() => {
    if (!open) return;
    clearTimeout(refreshTimer);
    refreshTimer = window.setTimeout(() => {
      refreshTimer = undefined;
      if (open) requery();
    }, 120);
  });
  for (const id of ["app", "modal-root"]) {
    const root = document.getElementById(id);
    if (root) observer.observe(root, { childList: true, subtree: true, characterData: true });
  }
}

function openFind(): void {
  build();
  if (!bar || !input) return;
  if (open) {
    input.focus();
    input.select();
    return;
  }

  lastFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  const editor = document.getElementById("editor") as HTMLTextAreaElement | null;
  if (editor && document.activeElement === editor && editor.selectionEnd > editor.selectionStart) {
    const picked = editor.value.slice(editor.selectionStart, editor.selectionEnd).trim();
    if (picked && !picked.includes("\n")) {
      query = picked;
      input.value = picked;
    }
  }

  open = true;
  bar.hidden = false;
  watch(true);
  input.focus();
  input.select();
  search(true);
}

function close(): void {
  if (!open) return;
  open = false;
  clearTimeout(refreshTimer);
  refreshTimer = undefined;
  watch(false);
  ranges = [];
  active = -1;
  if (bar) bar.hidden = true;
  if (countEl) countEl.textContent = "";
  bar?.classList.remove("miss");
  if (canPaint) {
    CSS.highlights.delete("find-match");
    CSS.highlights.delete("find-active");
  } else {
    getSelection()?.removeAllRanges();
  }
  const target = lastFocus;
  lastFocus = null;
  if (target?.isConnected) target.focus();
}

/** installFind binds Cmd+F once for the page, so every window the frontend
 * draws gets the same bar, dialogs included. */
export function installFind(): void {
  build();
  document.addEventListener("keydown", (e) => {
    const meta = e.metaKey || e.ctrlKey;
    if (meta) {
      const key = e.key.toLowerCase();
      if (key === "f") {
        e.preventDefault();
        if (open) {
          input?.focus();
          input?.select();
        } else {
          openFind();
        }
        return;
      }
      if (key === "g") {
        e.preventDefault();
        if (open) step(e.shiftKey);
        else openFind();
        return;
      }
    }
    // Escape closes the bar before it can close a dialog behind it.
    if (e.key === "Escape" && open) {
      e.preventDefault();
      e.stopImmediatePropagation();
      close();
    }
  });
}
