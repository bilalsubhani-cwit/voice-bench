import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import App from './App';
import { readJSON } from './storage';
import { DARK_QUERY, THEME_KEY, resolveTheme, type Theme } from './theme';
import './styles.css';

// Apply the saved theme before the first paint to avoid a flash.
document.documentElement.dataset.theme =
  resolveTheme(readJSON<Theme>(THEME_KEY) ?? 'system', window.matchMedia(DARK_QUERY).matches);

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
