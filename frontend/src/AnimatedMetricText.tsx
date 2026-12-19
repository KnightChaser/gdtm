import NumberFlow from "@number-flow/react";

interface Props {
  text: string;
  enabled?: boolean;
  grouping?: boolean;
}

const TOKEN_RE = /(\d[\d,]*(?:\.\d+)?)/g;

export function AnimatedMetricText({ text, enabled = false, grouping = true }: Props) {
  const supported = typeof CSS !== "undefined" && typeof CSS.registerProperty === "function";
  if (!enabled || !supported || !text) {
    return <>{text}</>;
  }

  const parts = text.split(TOKEN_RE);
  return (
    <>
      {parts.map((seg, idx) => {
        if (!seg) return null;
        if (idx % 2 === 1) {
          const val = Number(seg.replace(/,/g, ""));
          if (Number.isFinite(val)) {
            const dotIdx = seg.indexOf(".");
            const fracLen = dotIdx >= 0 ? seg.length - dotIdx - 1 : 0;
            const intPart = dotIdx >= 0 ? seg.slice(0, dotIdx) : seg;
            const minInt = intPart.length >= 2 && intPart.startsWith("0") ? intPart.length : 1;
            const useGrouping = seg.includes(",") || (Boolean(grouping) && minInt === 1);
            return (
              <NumberFlow
                key={idx}
                value={val}
                isolate
                transformTiming={{ duration: 0 }}
                spinTiming={{ duration: 200, easing: "ease-out" }}
                opacityTiming={{ duration: 150, easing: "ease-out" }}
                format={{
                  minimumIntegerDigits: minInt,
                  minimumFractionDigits: fracLen,
                  maximumFractionDigits: fracLen,
                  useGrouping
                }}
              />
            );
          }
        }
        return <span key={idx}>{seg}</span>;
      })}
    </>
  );
}
