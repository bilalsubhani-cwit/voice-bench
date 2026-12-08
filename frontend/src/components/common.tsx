import { Pause, Play } from 'lucide-react';
import { togglePlay, usePlayer } from '../audio';
import { chipLabel, splitTags, tokenFor } from '../tags';
import { useToast } from '../ui';

/** Text with [[style]], <break> and [sound] tags highlighted. */
export function TaggedText({ text }: { text: string }) {
  return (
    <>
      {splitTags(text).map((p, i) => (p.tag
        ? <span key={i} className={`tag tag-${p.tag}`}>{p.text}</span>
        : <span key={i}>{p.text}</span>))}
    </>
  );
}

export function PlayButton({ url, label, small }: { url: string; label: string; small?: boolean }) {
  const toast = useToast();
  const { playing } = usePlayer(url);
  const Icon = playing ? Pause : Play;
  return (
    <button type="button" className={small ? 'play-sm' : 'play'} aria-label={`${playing ? 'Pause' : 'Play'} ${label}`}
      onClick={() => togglePlay(url).catch(() => toast('Could not play this clip. It may have been deleted from the outputs folder.', 'error'))}>
      <Icon size={small ? 12 : 14} />
    </button>
  );
}

/** Style, pause, speed and sound chips that insert into a textarea. */
export function TagPalette({ tags, onInsert }: { tags: Record<string, string[]>; onInsert: (token: string) => void }) {
  return (
    <div className="palette">
      {Object.entries(tags).map(([group, list]) => (
        <div className="palette-group" key={group}>
          <span className="overline">{group}</span>
          {list.map(t => {
            const token = tokenFor(t);
            return (
              <button key={t} type="button" title={token} className={`chip chip-${group.toLowerCase()}`}
                onMouseDown={e => e.preventDefault() /* keep the caret in the textarea */}
                onClick={() => onInsert(token)}>
                {chipLabel(token)}
              </button>
            );
          })}
        </div>
      ))}
    </div>
  );
}
