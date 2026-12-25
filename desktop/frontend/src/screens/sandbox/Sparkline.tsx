// The small charts of the Overview tab: <Sparkline> for a measure, and
// <SparkBars> for the bytes of parts of the time. The pointer shows the time
// and the value of a point. A screen reader gets the text of label. The
// pictures are SVG elements that React makes: no text of the daemon is in
// them.

import { type PointerEvent, type ReactNode, useState } from "react";
import { linePaths, nearest, type Point, type Span } from "./overview.ts";

interface ChartProps {
  label: string;
  /** pick returns the index of the point at a place from 0 to 1, or -1. */
  pick: (x: number) => number;
  /** place returns the place of a point in percent, and its height when it has a dot. */
  place: (i: number) => { x: number; y?: number };
  /** text is the text of a point for the tooltip. */
  text: (i: number) => string;
  children: ReactNode;
}

function Chart({ label, pick, place, text, children }: ChartProps) {
  const [at, setAt] = useState(-1);
  const onMove = (e: PointerEvent<HTMLDivElement>) => {
    const r = e.currentTarget.getBoundingClientRect();
    setAt(r.width > 0 ? pick((e.clientX - r.left) / r.width) : -1);
  };
  const tip = at >= 0 ? text(at) : "";
  const p = tip ? place(at) : null;
  return (
    <div className="spark" role="img" aria-label={label} onPointerMove={onMove} onPointerLeave={() => setAt(-1)} data-testid="spark">
      <svg data-chart viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true" focusable="false">
        {children}
      </svg>
      {p ? (
        <>
          <span className="spark-line" style={{ left: `${p.x}%` }} />
          {p.y === undefined ? null : <span className="spark-dot" style={{ left: `${p.x}%`, top: `${p.y}%` }} />}
          <span className={p.x > 50 ? "spark-tip end" : "spark-tip"} style={p.x > 50 ? { right: `${100 - p.x}%` } : { left: `${p.x}%` }}>
            {tip}
          </span>
        </>
      ) : null}
    </div>
  );
}

/** clock returns a time with the seconds. */
export function clock(t: number): string {
  return new Date(t).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

export interface SparklineProps {
  label: string;
  points: readonly Point[];
  span: Span;
  /** max is the value at the top of the chart. */
  max: number;
  format: (v: number) => string;
}

export function Sparkline({ label, points, span, max, format }: SparklineProps) {
  const { line, area } = linePaths(points, span, max);
  const width = span.to - span.from;
  return (
    <Chart
      label={label}
      pick={(x) => nearest(points, span.from + x * width)}
      place={(i) => ({ x: ((points[i].t - span.from) / width) * 100, y: 100 - Math.min(1, points[i].v / max) * 100 })}
      text={(i) => (points[i] ? `${clock(points[i].t)}: ${format(points[i].v)}` : "")}
    >
      <path className="spark-area" d={area} />
      <path className="spark-stroke" d={line} vectorEffect="non-scaling-stroke" />
    </Chart>
  );
}

export interface SparkBarsProps {
  label: string;
  /** values are the heights of the bars. */
  values: readonly number[];
  max: number;
  text: (i: number) => string;
  /** faint tells that a bar is not in the part of the time that the user selected. */
  faint?: (i: number) => boolean;
}

export function SparkBars({ label, values, max, text, faint }: SparkBarsProps) {
  const step = 100 / Math.max(1, values.length);
  return (
    <Chart
      label={label}
      pick={(x) => Math.max(0, Math.min(values.length - 1, Math.floor(x * values.length)))}
      place={(i) => ({ x: (i + 0.5) * step })}
      text={(i) => (i < values.length ? text(i) : "")}
    >
      {values.map((v, i) => {
        // The smallest bar still shows.
        const h = v > 0 && max > 0 ? Math.max(3, Math.min(1, v / max) * 100) : 0;
        return h > 0 ? <rect key={i} className={faint?.(i) ? "spark-bar faint" : "spark-bar"} x={i * step + step * 0.14} width={step * 0.72} y={100 - h} height={h} /> : null;
      })}
    </Chart>
  );
}
