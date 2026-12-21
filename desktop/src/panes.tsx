import { useEffect, useRef, useState } from "react";

export function usePaneSize(pane: "navigation" | "output") {
  const side = pane === "navigation";
  const dimension = () => (side ? window.innerWidth : window.innerHeight);
  const key = pane + "Size";
  const [viewport, setViewport] = useState(dimension);
  const [preferred, setPreferred] = useState(() =>
    Number(localStorage.getItem(key)),
  );
  const drag = useRef<{ position: number; size: number }>(undefined);
  useEffect(() => {
    const resize = () => setViewport(dimension());
    window.addEventListener("resize", resize);
    return () => window.removeEventListener("resize", resize);
  }, []);
  useEffect(() => {
    if (preferred) localStorage.setItem(key, String(preferred));
    else localStorage.removeItem(key);
  }, [key, preferred]);

  // Clamp the displayed size without discarding a larger window's preference.
  const min = side ? 200 : 110;
  const max = Math.max(
    min,
    side ? Math.min(480, viewport - 590) : viewport - 240,
  );
  const clamp = (n: number) => Math.min(max, Math.max(min, Math.round(n)));
  const fallback = side ? Math.min(286, Math.max(218, viewport * 0.21)) : 240;
  const size = clamp(preferred || fallback);
  const handle = (
    <div
      className="splitter"
      role="separator"
      tabIndex={0}
      title="Drag to resize · Double-click to reset"
      aria-label={side ? "Resize navigation" : "Resize output"}
      aria-orientation={side ? "vertical" : "horizontal"}
      aria-valuemin={min}
      aria-valuemax={max}
      aria-valuenow={size}
      onDoubleClick={() => setPreferred(0)}
      onKeyDown={(e) => {
        const step = e.shiftKey ? 40 : 10;
        if (e.key === (side ? "ArrowRight" : "ArrowUp"))
          setPreferred(clamp(size + step));
        else if (e.key === (side ? "ArrowLeft" : "ArrowDown"))
          setPreferred(clamp(size - step));
        else if (e.key === "Home") setPreferred(min);
        else if (e.key === "End") setPreferred(max);
        else return;
        e.preventDefault();
      }}
      onPointerDown={(e) => {
        if (e.button !== 0 || !e.isPrimary) return;
        e.currentTarget.setPointerCapture(e.pointerId);
        drag.current = { position: side ? e.clientX : -e.clientY, size };
      }}
      onPointerMove={(e) => {
        const start = drag.current;
        if (!start || !e.currentTarget.hasPointerCapture(e.pointerId)) return;
        const position = side ? e.clientX : -e.clientY;
        setPreferred(clamp(start.size + position - start.position));
      }}
      onLostPointerCapture={() => {
        drag.current = undefined;
      }}
    />
  );
  return { size, handle };
}
