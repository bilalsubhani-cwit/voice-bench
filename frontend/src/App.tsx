import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Tabs, ToggleGroup } from 'radix-ui';
import {
  AudioLines, BrainCircuit, ChevronRight, Ear, FolderOpen, Headset, ListChecks, Menu, MessagesSquare, Moon, PanelLeftClose, PanelLeftOpen, PhoneCall, Search, SlidersHorizontal, Sun, Zap,
  type LucideIcon,
} from 'lucide-react';
import { fmtClock, fmtMs } from './api';
import { PROVIDERS } from './providers';
import { buildSearchIndex } from './searchIndex';
import { KEYS, usePersistentSettings, usePersistentState } from './storage';
import { DARK_QUERY, MOBILE_QUERY, THEME_KEY, resolveTheme, useMedia, type Theme } from './theme';
import { ConfirmProvider, HeaderSlot, ToastProvider, useToast } from './ui';
import { CommandPalette, type SearchItem } from './components/CommandPalette';
import { ProvidersTab } from './components/ProvidersTab';
import { PlaygroundTab } from './components/PlaygroundTab';
import { SuiteTab } from './components/SuiteTab';
import { LoadTestTab } from './components/LoadTestTab';
import { CallSimTab } from './components/CallSimTab';
import { SttSimTab } from './components/SttSimTab';
import { FullCallTab } from './components/FullCallTab';
import { LlmLoadTab } from './components/LlmLoadTab';
import { ConvoTab } from './components/ConvoTab';
import type { CasesFile, EnvInfo, HealthMap, LoadSnapshot, Results, SetupPage, Settings, TestCase } from './types';

type TabId = 'providers' | 'playground' | 'suite' | 'load' | 'calls' | 'stt' | 'full' | 'llm' | 'convo';

const NO_LINES: string[] = [];

/** The sidebar's groups, in order: setup, then the tests for each part of a call. */
const GROUPS = ['Setup', 'Voice (TTS)', 'Speech-to-text (STT)', 'LLM', 'Whole call'] as const;

const PAGES: { id: TabId; group: (typeof GROUPS)[number]; title: string; subtitle: string; icon: LucideIcon }[] = [
  { id: 'providers', group: 'Setup', title: 'Providers', subtitle: 'Endpoints, keys and settings for each voice, the speech-to-text and the LLMs.', icon: SlidersHorizontal },
  { id: 'playground', group: 'Voice (TTS)', title: 'Playground', subtitle: 'Type a line and hear every provider side by side.', icon: AudioLines },
  { id: 'suite', group: 'Voice (TTS)', title: 'Test suite', subtitle: 'Outbound-call lines, rated Pass / Partial / Fail.', icon: ListChecks },
  { id: 'load', group: 'Voice (TTS)', title: 'Load test', subtitle: 'Throughput and latency under concurrent requests.', icon: Zap },
  { id: 'calls', group: 'Voice (TTS)', title: 'Call simulation', subtitle: 'How many live streaming calls the voice can hold at once.', icon: PhoneCall },
  { id: 'stt', group: 'Speech-to-text (STT)', title: 'STT simulation', subtitle: 'How many live calls the speech-to-text can hear at once.', icon: Ear },
  { id: 'full', group: 'Whole call', title: 'Full call simulation', subtitle: 'How many calls the voice and speech-to-text can hold together.', icon: Headset },
  { id: 'llm', group: 'LLM', title: 'LLM load test', subtitle: 'How many people your LLM can answer at once, and how fast.', icon: BrainCircuit },
  { id: 'convo', group: 'Whole call', title: 'LLM call simulation', subtitle: 'Two LLMs hold real calls through the voice and speech-to-text.', icon: MessagesSquare },
];

/** Scroll to a field, open any collapsed section around it, focus it and flash it. */
function revealField(id: string) {
  const el = document.getElementById(id);
  if (!el) return;
  const closed = el.closest('.collapsible-content[data-state="closed"]');
  if (closed) (closed.parentElement?.querySelector('.collapsible-trigger') as HTMLElement | null)?.click();
  requestAnimationFrame(() => {
    el.scrollIntoView({ behavior: 'smooth', block: 'center' });
    const control = el.matches('input, textarea, button, [role="combobox"]') ? el
      : el.querySelector<HTMLElement>('input:not([type=hidden]):not([aria-hidden=true]), textarea, button[role="combobox"], button[role="switch"], button[role="checkbox"], button, [role="radio"]');
    control?.focus({ preventScroll: true });
    el.classList.remove('flash');
    void el.offsetWidth;
    el.classList.add('flash');
    setTimeout(() => el.classList.remove('flash'), 1800);
  });
}

function Shell() {
  const toast = useToast();
  const [settingsState, setSettingsState] = usePersistentSettings();
  const setSettings = (fn: (s: Settings) => Settings) => setSettingsState(fn);
  const [results, setResultsState] = usePersistentState<Results>(KEYS.results, () => ({}));
  const [customCases, setCustomCasesState] = usePersistentState<TestCase[]>(KEYS.cases, () => []);
  const [savedTab, setTab] = usePersistentState<TabId>(KEYS.topTab, () => 'providers');
  const [theme, setTheme] = usePersistentState<Theme>(THEME_KEY, () => 'system');
  const [health, setHealth] = usePersistentState<HealthMap>(KEYS.health, () => ({}));
  const [expanded, setExpanded] = usePersistentState<boolean>(KEYS.sidebar, () => true);
  const [data, setData] = useState<CasesFile>({ tags: {}, cases: [] });
  const [env, setEnv] = useState<EnvInfo>({});
  const [pgText, setPgText] = useState('');
  const [selectedProvider, setSelectedProvider] = useState<SetupPage>('chatterbox');
  const [loadSnap, setLoadSnap] = useState<LoadSnapshot | null>(null);
  const [drawer, setDrawer] = useState(false);
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [headerSlot, setHeaderSlot] = useState<HTMLElement | null>(null);
  const mainRef = useRef<HTMLElement>(null);
  const touchStart = useRef<{ x: number; y: number } | null>(null);

  const mobile = useMedia(MOBILE_QUERY);
  const shownTheme = resolveTheme(theme, useMedia(DARK_QUERY));
  const page = PAGES.find(p => p.id === savedTab) ?? PAGES[0];
  const tab = page.id;

  useEffect(() => { document.documentElement.dataset.theme = shownTheme; }, [shownTheme]);
  useEffect(() => { setDrawer(false); }, [mobile]);
  useEffect(() => { mainRef.current?.scrollTo(0, 0); }, [tab]);
  useEffect(() => {
    if (!drawer) return;
    const closeOnEscape = (event: KeyboardEvent) => { if (event.key === 'Escape') setDrawer(false); };
    window.addEventListener('keydown', closeOnEscape);
    return () => window.removeEventListener('keydown', closeOnEscape);
  }, [drawer]);

  useEffect(() => {
    fetch('/api/test-cases').then(r => r.json()).then(setData)
      .catch(e => toast(`Could not load test_cases.json (${e.message})`, 'error'));
    fetch('/api/env').then(r => r.json()).then(setEnv).catch(() => {});
  }, [toast]);

  const cases = useMemo(() => [...data.cases, ...customCases.map(c => ({ ...c, custom: true }))], [data.cases, customCases]);
  const searchItems = useMemo(buildSearchIndex, []);
  const enabledCount = PROVIDERS.filter(p => settingsState.providers[p.id].enabled).length;
  const counts: Partial<Record<TabId, string>> = { providers: `${enabledCount}/${PROVIDERS.length}`, suite: String(cases.length) };
  const runningPhase = loadSnap?.running
    ? loadSnap.phases?.find(p => p.status === 'running' || p.status === 'finishing') : undefined;

  const goTab = (id: TabId) => { setTab(id); setDrawer(false); };
  const openLlm = (llmId: string) => { setSelectedProvider(llmId ? `llm:${llmId}` : 'chatterbox'); goTab('providers'); };
  const openStt = () => { setSelectedProvider('stt'); goTab('providers'); };
  const toggleSide = () => (mobile ? setDrawer(d => !d) : setExpanded(e => !e));
  const openPalette = () => { setDrawer(false); setPaletteOpen(true); };
  const onPaletteChange = useCallback((open: boolean) => setPaletteOpen(open), []);

  const goTo = (item: SearchItem) => {
    if (item.provider) setSelectedProvider(item.provider);
    if (item.tab) setTab(item.tab as TabId);
    else if (mobile) setDrawer(true); // the item is in the sidebar
    else setExpanded(true);
    setTimeout(() => revealField(item.id), 60);
  };

  const stepTab = (direction: -1 | 1) => {
    const next = PAGES[PAGES.indexOf(page) + direction];
    if (next) setTab(next.id);
  };

  // Choosing the theme that's already pinned goes back to following the system.
  const pickTheme = (value: string) => {
    if (value) return setTheme(value as Theme);
    if (theme === 'system') return setTheme(shownTheme);
    setTheme('system');
    toast('Theme now follows your system setting.');
  };
  const themeTitle = (value: 'light' | 'dark', label: string) =>
    (theme === value ? `${label} (click again to follow your system)` : label);

  const openOutputs = async () => {
    const r = await fetch('/api/open-outputs', { method: 'POST' }).then(res => res.json()).catch(() => null);
    if (!r?.ok) toast(r?.path ? `Could not open it automatically. Audio is in ${r.path}` : 'Could not open the outputs folder.', 'error');
  };

  const navItem = ({ id, title, icon: Icon }: (typeof PAGES)[number]) => (
    <Tabs.Trigger key={id} value={id} className="nav-item">
      <Icon size={16} />
      <span className="grow">{title}</span>
      {id === 'load' && loadSnap?.running && <span className="run-dot" title="Running" />}
      {counts[id] && <span className="count">{counts[id]}</span>}
    </Tabs.Trigger>
  );

  const sidebar = (
    <aside className={`sidebar ${mobile ? 'is-drawer' : ''}`} id="sidebar">
      <div className="brand">
        <span className="brand-mark" aria-hidden><AudioLines size={15} /></span>
        <div className="brand-text">
          <span className="brand-name">Voice Bench</span>
          <span className="brand-sub">Voice-calling test bench</span>
        </div>
      </div>
      <button type="button" className="side-search" onClick={openPalette}>
        <Search size={14} /><span className="grow">Search</span><span className="kbd">⌘K</span>
      </button>
      <Tabs.List className="nav" aria-label="Sections" onClick={() => setDrawer(false)}>
        {GROUPS.map((g, i) => (
          <div key={g} className="nav-section">
            <div className={`overline nav-group ${i ? 'nav-group-next' : ''}`}>{g}</div>
            {PAGES.filter(p => p.group === g).map(navItem)}
          </div>
        ))}
      </Tabs.List>
      <div className="side-live">
        {runningPhase && (
          <button type="button" className="live-card" onClick={() => goTab('load')}>
            <span className="overline live-head"><span className="live-bar" />Load test running<span className="grow" />{fmtClock(runningPhase.elapsedS)}</span>
            <span className="live-row"><b>{runningPhase.name}</b><span className="mono">{runningPhase.done} / {runningPhase.total}</span></span>
            <span className="meter meter-on-tint"><span style={{ width: `${(100 * runningPhase.done) / Math.max(1, runningPhase.total)}%` }} /></span>
          </button>
        )}
      </div>
      <div className="side-health">
        <div className="overline">Health</div>
        {PROVIDERS.map(p => {
          const h = health[p.id];
          return (
            <button type="button" key={p.id} className={`health-row tone-${!h ? 'dorm' : h.ok ? 'ok' : 'err'}`}
              title={!h ? 'Not tested yet' : h.ok ? 'Connected at the last test' : h.error}
              onClick={() => { setSelectedProvider(p.id); goTab('providers'); }}>
              <span className="ledger-bar" aria-hidden /><span className="grow">{p.name}</span>
              <span className="mono health-ms">{!h ? '—' : h.ok ? fmtMs(h.ms!) : 'failed'}</span>
            </button>
          );
        })}
      </div>
      <div className="side-foot">
        <button type="button" className="outputs-btn" title="Open outputs folder" onClick={openOutputs}><FolderOpen size={15} />Outputs</button>
        <ToggleGroup.Root type="single" className="theme-switch" id="f-theme" value={shownTheme} aria-label="Theme" onValueChange={pickTheme}>
          <ToggleGroup.Item value="light" aria-label="Light" title={themeTitle('light', 'Light')}><Sun size={13} /></ToggleGroup.Item>
          <ToggleGroup.Item value="dark" aria-label="Dark" title={themeTitle('dark', 'Dark')}><Moon size={13} /></ToggleGroup.Item>
        </ToggleGroup.Root>
      </div>
    </aside>
  );

  const rail = (
    <aside className="rail" id="sidebar">
      <button type="button" className="rail-brand" title="Expand sidebar" aria-label="Expand sidebar" onClick={toggleSide}><AudioLines size={15} /></button>
      <button type="button" className="rail-item" title="Search (⌘K)" aria-label="Search" onClick={openPalette}><Search size={17} /></button>
      <span className="rail-rule" />
      <Tabs.List className="rail-nav" aria-label="Sections">
        {PAGES.map(({ id, group, title, icon: Icon }, i) => [
          i > 0 && PAGES[i - 1].group !== group && <span key={`rule-${group}`} className="rail-rule rail-rule-group" aria-hidden />,
          <Tabs.Trigger key={id} value={id} className="rail-item" title={`${group} · ${title}`} aria-label={title}>
            <Icon size={17} />
            {id === 'load' && loadSnap?.running && <span className="run-dot" />}
          </Tabs.Trigger>,
        ])}
      </Tabs.List>
    </aside>
  );

  const sideOpen = mobile ? drawer : expanded;
  const sideLabel = mobile ? (drawer ? 'Close navigation' : 'Open navigation') : expanded ? 'Collapse sidebar' : 'Expand sidebar';
  const SideIcon = mobile ? Menu : expanded ? PanelLeftClose : PanelLeftOpen;

  return (
    <HeaderSlot.Provider value={headerSlot}>
      <Tabs.Root value={tab} onValueChange={v => setTab(v as TabId)} orientation="vertical" className="app">
        {mobile && drawer && <div className="drawer-scrim" onClick={() => setDrawer(false)} />}
        {sideOpen ? sidebar : !mobile && rail}

        <div className="column">
          <header className="topbar">
            <button type="button" className="side-toggle" title={sideLabel} aria-label={sideLabel} aria-expanded={sideOpen}
              aria-controls="sidebar" onClick={toggleSide}><SideIcon size={17} /></button>
            <span className="topbar-rule" />
            <nav className="crumbs" aria-label="Breadcrumb">
              <button type="button" onClick={() => goTab(PAGES.find(p => p.group === page.group)!.id)}>{page.group}</button>
              <ChevronRight size={13} />
              <h1 aria-current="page">{page.title}</h1>
            </nav>
            {!mobile && <span className="page-sub">{page.subtitle}</span>}
            <span className="grow" />
            <div className="header-actions" ref={setHeaderSlot} />
          </header>

          <main className="main" ref={mainRef}
            onTouchStart={event => {
              const target = event.target;
              if (target instanceof Element && target.closest('input, textarea, button, a, [role="combobox"], [role="switch"], [role="checkbox"], [role="slider"], .scroll-x, .palette, .editor, .code-box')) {
                touchStart.current = null;
                return;
              }
              const touch = event.touches[0];
              touchStart.current = touch ? { x: touch.clientX, y: touch.clientY } : null;
            }}
            onTouchEnd={event => {
              const start = touchStart.current;
              touchStart.current = null;
              const touch = event.changedTouches[0];
              if (!start || !touch) return;
              const deltaX = touch.clientX - start.x;
              const deltaY = touch.clientY - start.y;
              if (Math.abs(deltaX) < 70 || Math.abs(deltaX) < Math.abs(deltaY) * 1.25) return;
              stepTab(deltaX < 0 ? 1 : -1);
            }}
            onTouchCancel={() => { touchStart.current = null; }}>
            {/* forceMount keeps each page's state (running suites, load-test polling) while you switch tabs */}
            <Tabs.Content value="providers" forceMount tabIndex={-1} className="page">
              <ProvidersTab active={tab === 'providers'} settings={settingsState} setSettings={setSettings} env={env}
                health={health} setHealth={setHealth} selected={selectedProvider} setSelected={setSelectedProvider} />
            </Tabs.Content>
            <Tabs.Content value="playground" forceMount tabIndex={-1} className="page">
              <PlaygroundTab active={tab === 'playground'} settings={settingsState} tags={data.tags} cases={cases} text={pgText} setText={setPgText} />
            </Tabs.Content>
            <Tabs.Content value="suite" forceMount tabIndex={-1} className="page">
              <SuiteTab active={tab === 'suite'} settings={settingsState} setSettings={setSettings} tags={data.tags} cases={cases}
                customCases={customCases} setCustomCases={fn => setCustomCasesState(fn)}
                results={results} setResults={fn => setResultsState(fn)}
                openInPlayground={t => { setPgText(t); setTab('playground'); }} />
            </Tabs.Content>
            <Tabs.Content value="load" forceMount tabIndex={-1} className="page">
              <LoadTestTab active={tab === 'load'} settings={settingsState} setSettings={setSettings} cases={cases}
                snap={loadSnap} setSnap={setLoadSnap} />
            </Tabs.Content>
            <Tabs.Content value="calls" forceMount tabIndex={-1} className="page">
              <CallSimTab active={tab === 'calls'} settings={settingsState} setSettings={setSettings} cases={cases}
                shortOpeners={data.callOpeners ?? NO_LINES} shortReplies={data.callReplies ?? NO_LINES} />
            </Tabs.Content>
            <Tabs.Content value="stt" forceMount tabIndex={-1} className="page">
              <SttSimTab active={tab === 'stt'} settings={settingsState} setSettings={setSettings} env={env}
                openSetup={() => { setSelectedProvider('stt'); goTab('providers'); }}
                callerLines={data.callerLines ?? NO_LINES} />
            </Tabs.Content>
            <Tabs.Content value="full" forceMount tabIndex={-1} className="page">
              <FullCallTab active={tab === 'full'} settings={settingsState} setSettings={setSettings} env={env} cases={cases}
                shortOpeners={data.callOpeners ?? NO_LINES} shortReplies={data.callReplies ?? NO_LINES}
                callerLines={data.callerLines ?? NO_LINES}
                go={to => { if (to === 'stt') { setSelectedProvider('stt'); goTab('providers'); } else goTab('calls'); }} />
            </Tabs.Content>
            <Tabs.Content value="llm" forceMount tabIndex={-1} className="page">
              <LlmLoadTab active={tab === 'llm'} settings={settingsState} setSettings={setSettings}
                prompts={data.llmPrompts ?? NO_LINES} openSetup={openLlm} />
            </Tabs.Content>
            <Tabs.Content value="convo" forceMount tabIndex={-1} className="page">
              <ConvoTab active={tab === 'convo'} settings={settingsState} setSettings={setSettings} env={env} openSetup={openLlm} openStt={openStt} />
            </Tabs.Content>
          </main>
        </div>
        <CommandPalette open={paletteOpen} onOpenChange={onPaletteChange} items={searchItems} onSelect={goTo} />
      </Tabs.Root>
    </HeaderSlot.Provider>
  );
}

export default function App() {
  return (
    <ToastProvider>
      <ConfirmProvider>
        <Shell />
      </ConfirmProvider>
    </ToastProvider>
  );
}
