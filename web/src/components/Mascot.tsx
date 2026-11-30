import { useEffect, useState } from "react";

export type Pose = "wand" | "wave" | "orb" | "balloon";
export const POSES: Pose[] = ["wand", "wave", "orb", "balloon"];

const orange = "#ff6a1a";
const dark = "#1d1b3a";

function Eyes({ kind }: { kind: "open" | "dots" | "happy" }) {
  if (kind === "happy") {
    // half-moon eyes: a flat lid on top, round below
    return (
      <g fill="#fff">
        <path d="M40.5 63h9a4.5 4.5 0 0 1-9 0z" />
        <path d="M54.5 63h9a4.5 4.5 0 0 1-9 0z" />
      </g>
    );
  }
  return (
    <g className="logo-blink" style={{ transformOrigin: "52px 63px" }}>
      <ellipse cx="45" cy="63" rx={kind === "dots" ? 3.8 : 4.4} ry={kind === "dots" ? 4.2 : 4.8} fill="#fff" />
      <ellipse cx="59" cy="63" rx={kind === "dots" ? 3.8 : 4.4} ry={kind === "dots" ? 4.2 : 4.8} fill="#fff" />
      {kind === "open" && (
        <>
          <circle cx="46" cy="64" r="1.8" fill={dark} />
          <circle cx="60" cy="64" r="1.8" fill={dark} />
        </>
      )}
    </g>
  );
}

/**
 * The Nomi mascot in four poses (wand, wave, orb, balloon). Pure SVG, animated with
 * CSS only. Decorative: the text next to it always carries the meaning.
 */
export function Mascot({ pose = "balloon", size = 44, className = "" }: { pose?: Pose; size?: number; className?: string }) {
  const eyes = pose === "balloon" ? "open" : pose === "wave" ? "happy" : "dots";
  return (
    <svg viewBox="0 0 120 120" width={size} height={size} aria-hidden className={`overflow-visible ${className}`}>
      <ellipse className="logo-shadow" cx="52" cy="110" rx="24" ry="3" fill="#1f2430" opacity="0.14" />

      {pose === "balloon" && (
        <g className="logo-sway" style={{ transformOrigin: "68px 84px" }}>
          <path d="M88 49 Q92 68 68 84" fill="none" stroke="#1f2430" strokeWidth="1.2" strokeLinecap="round" />
          <ellipse cx="88" cy="28" rx="17" ry="20" fill="#ffc933" />
          <path d="M85 47l3 5 3-5z" fill="#f0a800" />
          <ellipse cx="81" cy="20" rx="3.6" ry="6.5" fill="#fff" opacity="0.55" transform="rotate(20 81 20)" />
        </g>
      )}

      <g className="logo-bob">
        <rect x="38" y="100" width="12" height="7" rx="3.5" fill={orange} />
        <rect x="54" y="100" width="12" height="7" rx="3.5" fill={orange} />
        <rect x="40" y="86" width="24" height="17" rx="7" fill={orange} />
        {pose !== "orb" && <path d="M40 94q-5 1-7 6" fill="none" stroke={orange} strokeWidth="5" strokeLinecap="round" />}

        {pose === "balloon" && (
          <g className="logo-arm" style={{ transformOrigin: "62px 92px" }}>
            <path d="M62 92q7 0 6-8" fill="none" stroke={orange} strokeWidth="5" strokeLinecap="round" />
            <circle cx="68" cy="84" r="3.2" fill={orange} />
          </g>
        )}
        {pose === "wave" && (
          <g className="logo-wave-big" style={{ transformOrigin: "62px 92px" }}>
            <path d="M62 92q16-1 19-14" fill="none" stroke={orange} strokeWidth="5" strokeLinecap="round" />
            <circle cx="81" cy="77" r="3.4" fill={orange} />
          </g>
        )}
        {pose === "wand" && (
          <g>
            <path d="M62 92q9 1 14-3" fill="none" stroke={orange} strokeWidth="5" strokeLinecap="round" />
            <line x1="73" y1="93" x2="94" y2="71" stroke="#1f2430" strokeWidth="3" strokeLinecap="round" />
            <circle cx="76" cy="90" r="3.4" fill={orange} />
            <path className="logo-twinkle" d="M97 62l2.8 5.200L105 70l-5.2 2.800L97 78l-2.8-5.200L89 70l5.2-2.800z" fill="#ffc933" />
            <path className="logo-twinkle logo-twinkle-2" d="M106 56l1.2 2.3 2.3 1.2-2.3 1.200L106 63l-1.2-2.3-2.3-1.2 2.3-1.200z" fill="#ffc933" />
            <path className="logo-twinkle logo-twinkle-3" d="M104 77l1 1.9 1.9 1-1.9 1-1 1.9-1-1.9-1.9-1 1.9-1z" fill="#ffc933" />
          </g>
        )}

        <path
          d="M28 62C28 50 36 42 46 40L44 30Q50 34 54 40C66 40 76 48 76 62L76 74C76 82 70 88 62 88H42C34 88 28 82 28 74Z"
          fill={orange}
        />
        <rect x="23" y="60" width="7" height="13" rx="3.5" fill="#2a2745" />
        <rect x="74" y="60" width="7" height="13" rx="3.5" fill="#2a2745" />
        <rect x="34" y="50" width="36" height="28" rx="11" fill={dark} />
        <Eyes kind={eyes} />
        <path d="M48.5 71.500q3.5 3.5 7 0" fill="none" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" />

        {pose === "orb" && (
          <g>
            <g className="logo-orb" style={{ transformOrigin: "52px 96px" }}>
              <circle cx="52" cy="96" r="9.5" fill="#2bb8c4" />
              <circle cx="52" cy="98" r="6.5" fill="#5fd8de" opacity="0.5" />
              <ellipse cx="48.5" cy="91.5" rx="3.2" ry="2" fill="#fff" opacity="0.7" transform="rotate(-30 48.5 91.5)" />
            </g>
            <circle cx="42" cy="98" r="3.4" fill={orange} />
            <circle cx="62" cy="98" r="3.4" fill={orange} />
          </g>
        )}
      </g>
    </svg>
  );
}

/** The same mascot used as the app logo (balloon pose). */
export function Logo({ size = 44, className = "" }: { size?: number; className?: string }) {
  return <Mascot pose="balloon" size={size} className={className} />;
}

const reduceMotion = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;

/**
 * Cycles the four poses, one every `interval` ms, each popping in a little.
 * With "reduce motion" on it holds one still pose instead of changing by itself.
 */
export function MascotShow({ size = 112, interval = 3000 }: { size?: number; interval?: number }) {
  const [i, setI] = useState(0);
  useEffect(() => {
    if (reduceMotion()) return;
    const t = setInterval(() => setI((n) => (n + 1) % POSES.length), interval);
    return () => clearInterval(t);
  }, [interval]);
  return (
    <div key={i} className="mascot-pop">
      <Mascot pose={POSES[i]} size={size} />
    </div>
  );
}
