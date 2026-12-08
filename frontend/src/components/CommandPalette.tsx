import { useEffect, useMemo, useRef, useState } from 'react';
import { Dialog } from 'radix-ui';
import { Search, type LucideIcon } from 'lucide-react';
import type { SetupPage } from '../types';

export interface SearchItem {
  id: string; // DOM id of the field to jump to
  label: string;
  where: string; // e.g. "Providers › Advanced"
  tab: string; // empty = the sidebar
  icon: LucideIcon;
  provider?: SetupPage; // provider to select first
  keywords?: string;
}

const MAX_RESULTS = 9;
const norm = (s: string) => s.toLowerCase();

export function CommandPalette({ open, onOpenChange, items, onSelect }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  items: SearchItem[];
  onSelect: (item: SearchItem) => void;
}) {
  const [query, setQuery] = useState('');
  const [active, setActive] = useState(0);
  const listRef = useRef<HTMLDivElement>(null);
  const picked = useRef(false);

  // Ctrl/Cmd+K opens search from anywhere. Ctrl+/ was the old shortcut and still works.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && (e.key.toLowerCase() === 'k' || e.key === '/')) {
        e.preventDefault(); // otherwise the browser's own Ctrl+K takes over
        // Don't stack search on top of a confirmation or the Add case form.
        if (!document.querySelector('[role="dialog"], [role="alertdialog"]')) onOpenChange(true);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onOpenChange]);

  useEffect(() => { if (open) { setQuery(''); setActive(0); picked.current = false; } }, [open]);
  useEffect(() => { listRef.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' }); }, [active]);

  const matches = useMemo(() => {
    const words = norm(query).split(/\s+/).filter(Boolean);
    const list = items.filter(it => {
      const hay = norm(`${it.label} ${it.where} ${it.keywords ?? ''}`);
      return words.every(w => hay.includes(w));
    });
    // label matches first
    if (words.length) list.sort((a, b) => Number(!norm(a.label).includes(words[0])) - Number(!norm(b.label).includes(words[0])));
    return list.slice(0, MAX_RESULTS);
  }, [items, query]);

  const choose = (it: SearchItem) => {
    picked.current = true;
    onOpenChange(false);
    onSelect(it);
  };

  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="overlay" />
        <Dialog.Content className="cmdk" aria-describedby={undefined}
          onCloseAutoFocus={e => { if (picked.current) e.preventDefault(); /* focus goes to the chosen field */ }}>
          <Dialog.Title className="sr-only">Search</Dialog.Title>
          <div className="cmdk-head">
            <Search size={16} />
            <input value={query} placeholder="Search settings, fields and actions…" spellCheck={false}
              role="combobox" aria-label="Search" aria-expanded aria-controls="cmdk-results"
              aria-activedescendant={matches[active] ? `cmdk-${matches[active].id}` : undefined}
              onChange={e => { setQuery(e.target.value); setActive(0); }}
              onKeyDown={e => {
                if (e.key === 'ArrowDown') { e.preventDefault(); setActive(a => Math.min(a + 1, matches.length - 1)); }
                else if (e.key === 'ArrowUp') { e.preventDefault(); setActive(a => Math.max(a - 1, 0)); }
                else if (e.key === 'Enter' && matches[active]) { e.preventDefault(); choose(matches[active]); }
              }} />
            <span className="kbd kbd-esc">esc</span>
          </div>
          <div className="cmdk-list" id="cmdk-results" role="listbox" ref={listRef}>
            {matches.map((it, i) => (
              <div key={it.id} id={`cmdk-${it.id}`} role="option" aria-selected={i === active} className="cmdk-item"
                onMouseMove={() => setActive(i)} onClick={() => choose(it)}>
                <it.icon size={15} />
                <span className="cmdk-label">{it.label}</span>
                <span className="cmdk-where">{it.where}</span>
              </div>
            ))}
            {!matches.length && <div className="cmdk-none">Nothing matches “{query}”.</div>}
          </div>
          <div className="cmdk-foot"><span>↑↓ move</span><span>↵ open</span><span>esc close</span></div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
