import { useSyncExternalStore } from 'react';

export type Theme = 'light' | 'dark' | 'system';
export const THEME_KEY = 'ttsPlayground.v2.theme';
export const DARK_QUERY = '(prefers-color-scheme: dark)';
export const MOBILE_QUERY = '(max-width: 819.98px)';

export const resolveTheme = (theme: Theme, systemDark: boolean): 'light' | 'dark' =>
  (theme === 'dark' || (theme !== 'light' && systemDark) ? 'dark' : 'light');

export function useMedia(query: string): boolean {
  return useSyncExternalStore(
    fn => {
      const mq = window.matchMedia(query);
      mq.addEventListener('change', fn);
      return () => mq.removeEventListener('change', fn);
    },
    () => window.matchMedia(query).matches,
  );
}
