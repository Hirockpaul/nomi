const bodies = ["#ffe08a", "#cfe3ff", "#c9f0dd", "#ffd0dc", "#e4dcff", "#ffd9b8"];

/** Same name, same color, for as long as the computer exists. */
export function blobColor(name: string): string {
  let h = 0;
  for (const ch of name) h = (h * 31 + ch.charCodeAt(0)) >>> 0;
  return bodies[h % bodies.length];
}

export type BlobMood = "running" | "stopped" | "created" | "waiting";

/**
 * A little creature whose face shows the computer's state. The face is decoration:
 * state is always also written out next to it, never color or face alone.
 */
export function Blob({ name, mood, size = 44 }: { name: string; mood: BlobMood; size?: number }) {
  const ink = "#1f2430";
  const eye = { fill: ink } as const;
  return (
    <svg viewBox="0 0 48 48" width={size} height={size} aria-hidden className="shrink-0 overflow-visible">
      <path
        d="M9 31c-2-13 5-23 15-23s17 10 15 23c-.6 5-4 8-8 8H17c-4 0-7.400-3-8-8z"
        fill={blobColor(name)}
        stroke={ink}
        strokeWidth="2.4"
        strokeLinejoin="round"
      />
      <ellipse cx="14.500" cy="29" rx="3" ry="2" fill="#ff9fb8" opacity="0.8" />
      <ellipse cx="33.500" cy="29" rx="3" ry="2" fill="#ff9fb8" opacity="0.8" />
      {mood === "stopped" ? (
        <g fill="none" stroke={ink} strokeWidth="2.2" strokeLinecap="round">
          <path d="M16 24q2.500 2.500 5 0" />
          <path d="M27 24q2.500 2.500 5 0" />
          <path d="M22 31q2 1.500 4 0" />
          <path className="blob-z" d="M37 11h5l-5 6h5" strokeWidth="1.800" />
        </g>
      ) : (
        <>
          <g className={mood === "running" ? "blob-blink" : undefined} style={{ transformOrigin: "24px 24px" }}>
            <circle cx="18" cy="24" r="2.600" {...eye} />
            <circle cx="30" cy="24" r="2.600" {...eye} />
            <circle cx="18.900" cy="23" r="0.900" fill="#fff" />
            <circle cx="30.900" cy="23" r="0.900" fill="#fff" />
          </g>
          {mood === "waiting" ? (
            <>
              <ellipse cx="24" cy="32" rx="2.200" ry="2.800" fill={ink} />
              <text x="38" y="12" fontSize="13" fontWeight="800" fill={ink} className="blob-bob">?</text>
            </>
          ) : mood === "created" ? (
            <path d="M21 32h6" stroke={ink} strokeWidth="2.200" strokeLinecap="round" />
          ) : (
            <path d="M20 31q4 4 8 0" fill="none" stroke={ink} strokeWidth="2.200" strokeLinecap="round" />
          )}
        </>
      )}
    </svg>
  );
}
