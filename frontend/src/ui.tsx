import { createContext, useCallback, useContext, useId, useRef, useState, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { AlertDialog, Checkbox, Label, Select, Switch, Toast } from 'radix-ui';
import { Check, ChevronDown, ChevronUp, Eye, EyeOff, Minus, TriangleAlert, X, type LucideIcon } from 'lucide-react';

/* ------------------------------------------------------------------ header actions */

/** The header's right-hand side. Each page puts its own buttons there. */
export const HeaderSlot = createContext<HTMLElement | null>(null);

export function HeaderActions({ show, children }: { show: boolean; children: ReactNode }) {
  const slot = useContext(HeaderSlot);
  return show && slot ? createPortal(children, slot) : null;
}

/* ------------------------------------------------------------------ toasts */
type Tone = 'info' | 'error' | 'success';
const ToastCtx = createContext<(msg: string, tone?: Tone) => void>(() => {});
export const useToast = () => useContext(ToastCtx);

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<{ id: number; msg: string; tone: Tone }[]>([]);
  const push = useCallback((msg: string, tone: Tone = 'info') => {
    setItems(list => [...list, { id: Date.now() + Math.random(), msg, tone }]);
  }, []);
  return (
    <Toast.Provider swipeDirection="right" duration={3500}>
      <ToastCtx.Provider value={push}>{children}</ToastCtx.Provider>
      {items.map(t => (
        <Toast.Root key={t.id} className={`toast toast-${t.tone}`}
          onOpenChange={open => { if (!open) setItems(list => list.filter(x => x.id !== t.id)); }}>
          <span className="toast-bar" aria-hidden />
          <Toast.Description className="toast-text">{t.msg}</Toast.Description>
          <Toast.Close className="toast-close" aria-label="Dismiss"><X size={14} /></Toast.Close>
        </Toast.Root>
      ))}
      <Toast.Viewport className="toast-viewport" />
    </Toast.Provider>
  );
}

/* ------------------------------------------------------------------ confirm dialog */
interface ConfirmOptions {
  title: string;
  plan?: { name: string; detail: string }[]; // summary box: what will run
  totals?: { label: string; value: string }[]; // summary box: last rows
  description?: ReactNode;
  warning?: string;
  confirmLabel?: string;
  confirmIcon?: LucideIcon;
  danger?: boolean;
}
const ConfirmCtx = createContext<(o: ConfirmOptions) => Promise<boolean>>(async () => false);
export const useConfirm = () => useContext(ConfirmCtx);

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [opts, setOpts] = useState<ConfirmOptions | null>(null);
  const resolver = useRef<((v: boolean) => void) | null>(null);
  const confirm = useCallback((o: ConfirmOptions) => new Promise<boolean>(resolve => {
    resolver.current = resolve;
    setOpts(o);
  }), []);
  const finish = (v: boolean) => {
    resolver.current?.(v);
    resolver.current = null;
    setOpts(null);
  };
  const Icon = opts?.confirmIcon;
  return (
    <ConfirmCtx.Provider value={confirm}>
      {children}
      <AlertDialog.Root open={!!opts} onOpenChange={open => { if (!open) finish(false); }}>
        <AlertDialog.Portal>
          <AlertDialog.Overlay className="overlay" />
          <AlertDialog.Content className="dialog">
            <AlertDialog.Title className="dialog-title">{opts?.title}</AlertDialog.Title>
            <AlertDialog.Description asChild>
              <div className="dialog-body">
                {(opts?.plan || opts?.totals) && (
                  <div className="dialog-plan">
                    {opts.plan?.map(p => (
                      <div className="dialog-plan-row" key={p.name}><b>{p.name}</b><span className="mono">{p.detail}</span></div>
                    ))}
                    {opts.totals?.map(t => (
                      <div className="dialog-plan-total" key={t.label}><span>{t.label}</span><b>{t.value}</b></div>
                    ))}
                  </div>
                )}
                {(opts?.description || opts?.warning) && (
                  <div className="dialog-desc">
                    {opts.description}
                    {opts.warning && <span className="dialog-warn"><TriangleAlert size={14} />{opts.warning}</span>}
                  </div>
                )}
              </div>
            </AlertDialog.Description>
            <div className="dialog-actions">
              <AlertDialog.Cancel className="btn btn-md btn-wide" onClick={() => finish(false)}>Cancel</AlertDialog.Cancel>
              <AlertDialog.Action className={`btn btn-md btn-wide ${opts?.danger ? 'btn-danger' : 'btn-primary'}`} onClick={() => finish(true)}>
                {Icon && <Icon size={13} />}{opts?.confirmLabel ?? 'Continue'}
              </AlertDialog.Action>
            </div>
          </AlertDialog.Content>
        </AlertDialog.Portal>
      </AlertDialog.Root>
    </ConfirmCtx.Provider>
  );
}

/* ------------------------------------------------------------------ status and layout pieces */

export type LedgerTone = 'ok' | 'run' | 'err' | 'warn' | 'dorm';

/** Status marker: a small coloured bar and a mono uppercase label. */
export function Ledger({ tone, children, title, className }: { tone: LedgerTone; children: ReactNode; title?: string; className?: string }) {
  return (
    <span className={`ledger tone-${tone} ${className ?? ''}`} title={title}>
      <span className="ledger-bar" aria-hidden />{children}
    </span>
  );
}

export function EmptyState({ icon: Icon, title, children }: { icon: LucideIcon; title: string; children: ReactNode }) {
  return (
    <div className="empty">
      <span className="empty-icon"><Icon size={16} /></span>
      <span className="empty-title">{title}</span>
      <span className="empty-text">{children}</span>
    </div>
  );
}

/* ------------------------------------------------------------------ form pieces */

/** A labelled form row. `id` makes it reachable from search. */
export function Field({ id, label, action, hint, title, children }: {
  id?: string; label: ReactNode; action?: ReactNode; hint?: ReactNode; title?: string; children: ReactNode;
}) {
  return (
    <div className="field" id={id} title={title}>
      {action
        ? <div className="field-head"><span className="field-label">{label}</span>{action}</div>
        : <span className="field-label">{label}</span>}
      {children}
      {hint && <span className="field-hint">{hint}</span>}
    </div>
  );
}

/** An input (or inputs) with a unit such as "sec" on the right. */
export function UnitBox({ unit, small, children }: { unit: string; small?: boolean; children: ReactNode }) {
  return <div className={`unit-box ${small ? 'unit-box-sm' : ''}`}>{children}<span className="unit">{unit}</span></div>;
}

export type Option = { value: string; label: string };
export type OptionGroup = { group: string; items: Option[] };

export function SelectField({ value, onValueChange, options, placeholder, ariaLabel, className, icon: Icon, disabled }: {
  value: string; onValueChange: (v: string) => void; options: (Option | OptionGroup)[];
  placeholder?: string; ariaLabel?: string; className?: string; icon?: LucideIcon; disabled?: boolean;
}) {
  const item = (o: Option) => (
    <Select.Item key={o.value} value={o.value} className="menu-item">
      <span className="menu-item-text"><Select.ItemText>{o.label}</Select.ItemText></span>
      <Select.ItemIndicator className="menu-check"><Check size={13} /></Select.ItemIndicator>
    </Select.Item>
  );
  return (
    <Select.Root value={value} onValueChange={onValueChange} disabled={disabled}>
      <Select.Trigger className={`select ${className ?? ''}`} aria-label={ariaLabel}>
        <span className="select-value">
          {Icon && <Icon size={14} />}
          <span className="ellipsis"><Select.Value placeholder={placeholder} /></span>
        </span>
        <Select.Icon className="select-icon"><ChevronDown size={14} /></Select.Icon>
      </Select.Trigger>
      <Select.Portal>
        <Select.Content className="menu select-menu" position="popper" sideOffset={4} collisionPadding={8}>
          <Select.ScrollUpButton className="menu-scroll"><ChevronUp size={14} /></Select.ScrollUpButton>
          <Select.Viewport>
            {options.map(o => ('group' in o ? (
              <Select.Group key={o.group}>
                <Select.Label className="overline menu-label">{o.group}</Select.Label>
                {o.items.map(item)}
              </Select.Group>
            ) : item(o)))}
          </Select.Viewport>
          <Select.ScrollDownButton className="menu-scroll"><ChevronDown size={14} /></Select.ScrollDownButton>
        </Select.Content>
      </Select.Portal>
    </Select.Root>
  );
}

export function CheckboxField({ checked, onCheckedChange, children, ariaLabel, className }: {
  checked: boolean | 'indeterminate'; onCheckedChange: (v: boolean) => void; children?: ReactNode; ariaLabel?: string; className?: string;
}) {
  const id = useId();
  return (
    <span className={`check ${className ?? ''}`}>
      <Checkbox.Root id={id} className="checkbox" checked={checked} aria-label={ariaLabel}
        onCheckedChange={v => onCheckedChange(v === true)}>
        <Checkbox.Indicator className="checkbox-indicator">
          {checked === 'indeterminate' ? <Minus size={11} /> : <Check size={11} />}
        </Checkbox.Indicator>
      </Checkbox.Root>
      {children && <Label.Root htmlFor={id} className="check-label">{children}</Label.Root>}
    </span>
  );
}

export function SwitchField({ checked, onCheckedChange, label }: {
  checked: boolean; onCheckedChange: (v: boolean) => void; label: string;
}) {
  const id = useId();
  return (
    <span className="switch-field">
      <Label.Root htmlFor={id}>{label}</Label.Root>
      <Switch.Root id={id} className="switch" checked={checked} onCheckedChange={onCheckedChange}>
        <Switch.Thumb className="switch-thumb" />
      </Switch.Root>
    </span>
  );
}

export function SecretInput({ value, onChange, placeholder }: {
  value: string; onChange: (v: string) => void; placeholder?: string;
}) {
  const [show, setShow] = useState(false);
  return (
    <div className="unit-box">
      <input type={show ? 'text' : 'password'} autoComplete="off" spellCheck={false} aria-label="API key"
        value={value} placeholder={placeholder} onChange={e => onChange(e.target.value)} />
      <button type="button" className="secret-toggle" onClick={() => setShow(s => !s)}
        aria-label={show ? 'Hide key' : 'Show key'} title={show ? 'Hide key' : 'Show key'}>
        {show ? <EyeOff size={15} /> : <Eye size={15} />}
      </button>
    </div>
  );
}
