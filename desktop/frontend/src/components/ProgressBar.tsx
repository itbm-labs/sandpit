// <ProgressBar> shows how far a job is. With no percent, the bar moves to
// tell that the job runs, and a screen reader says "busy" with no number.

export interface ProgressBarProps {
  /** percent is from 0 to 100, or null when it is not known. */
  percent: number | null;
  /** label tells what runs, for example "Download the base image". */
  label: string;
  /** text is the progress as text, for example "Step 3 of 7". */
  text?: string;
}

export function ProgressBar({ percent, label, text }: ProgressBarProps) {
  const known = percent !== null && Number.isFinite(percent);
  const value = known ? Math.round(Math.min(100, Math.max(0, percent))) : undefined;
  return (
    <div
      className={known ? "progress" : "progress busy"}
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={value}
      aria-valuetext={text || undefined}
      data-testid="progress"
    >
      <div className="progress-fill" style={known ? { width: `${value}%` } : undefined} />
    </div>
  );
}
