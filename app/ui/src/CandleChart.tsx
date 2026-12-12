import {
  CandlestickSeries,
  ColorType,
  createChart,
  createSeriesMarkers,
  type IChartApi,
  type ISeriesApi,
  type ISeriesMarkersPluginApi,
  type SeriesMarker,
  type Time,
  type UTCTimestamp,
} from "lightweight-charts";
import { useEffect, useRef } from "react";
import type { Candle, Interval } from "./api";
import { toSeconds } from "./markers";

export interface ChartMarker {
  time: number; // the bar's open time, Unix seconds
  text: string;
  focused: boolean;
}

interface Props {
  candles: Candle[];
  interval: Interval;
  markers: ChartMarker[];
  /** A bar to scroll to and centre once, e.g. the clicked signal's. Changing it scrolls again. */
  focus: number | null;
  label: string;
}

/**
 * The library draws Unix times as UTC. Intraday bars are shifted by the local offset so the axis reads
 * in local time like the signal feed; daily bars stay on their UTC date.
 */
function chartTime(seconds: number, interval: Interval): UTCTimestamp {
  const shift = interval === "1day" ? 0 : -new Date(seconds * 1000).getTimezoneOffset() * 60;
  return (seconds + shift) as UTCTimestamp;
}

const dark = () => window.matchMedia?.("(prefers-color-scheme: dark)").matches ?? false;

function palette() {
  return dark()
    ? { bg: "#1a222b", text: "#9aa8b6", grid: "#232d38", up: "#58c08f", down: "#f3a39b", mark: "#82b4ee", focus: "#ffd36b" }
    : { bg: "#fbfcfd", text: "#536271", grid: "#edf1f4", up: "#23845a", down: "#c0392b", mark: "#1f5fa8", focus: "#b7791f" };
}

/** A candlestick chart (TradingView Lightweight Charts, Apache-2.0; its attribution logo stays on). */
export function CandleChart({ candles, interval, markers, focus, label }: Props) {
  const box = useRef<HTMLDivElement>(null);
  const chart = useRef<IChartApi | null>(null);
  const series = useRef<ISeriesApi<"Candlestick"> | null>(null);
  const marks = useRef<ISeriesMarkersPluginApi<Time> | null>(null);
  const focused = useRef<string | null>(null);

  useEffect(() => {
    const c = palette();
    const api = createChart(box.current!, {
      autoSize: true,
      layout: { background: { type: ColorType.Solid, color: c.bg }, textColor: c.text, attributionLogo: true },
      grid: { vertLines: { color: c.grid }, horzLines: { color: c.grid } },
      rightPriceScale: { borderVisible: false },
      timeScale: { borderVisible: false, rightOffset: 4 },
    });
    const s = api.addSeries(CandlestickSeries, {
      upColor: c.up,
      downColor: c.down,
      wickUpColor: c.up,
      wickDownColor: c.down,
      borderVisible: false,
      priceFormat: { type: "price", precision: 5, minMove: 0.00001 },
    });
    chart.current = api;
    series.current = s;
    marks.current = createSeriesMarkers(s, []);
    return () => {
      api.remove();
      chart.current = series.current = marks.current = null;
    };
  }, []);

  useEffect(() => {
    chart.current?.applyOptions({ timeScale: { timeVisible: interval !== "1day", secondsVisible: false } });
  }, [interval]);

  useEffect(() => {
    if (!series.current) return;
    series.current.setData(
      candles.map((k) => ({ time: chartTime(toSeconds(k.time), interval), open: k.open, high: k.high, low: k.low, close: k.close })),
    );
    series.current.applyOptions({ priceFormat: priceFormat(candles) });
  }, [candles, interval]);

  useEffect(() => {
    const c = palette();
    const list: SeriesMarker<Time>[] = [...markers]
      .sort((a, b) => a.time - b.time || Number(a.focused) - Number(b.focused))
      .map((m) => ({
        time: chartTime(m.time, interval),
        position: "aboveBar",
        shape: "arrowDown",
        color: m.focused ? c.focus : c.mark,
        text: m.text,
        size: m.focused ? 2 : 1,
      }));
    marks.current?.setMarkers(list);
  }, [markers, interval]);

  // Scroll to the focused bar once per focus (not on every 30 s refresh, which would undo the trader's panning).
  useEffect(() => {
    const key = `${interval}|${focus}`;
    if (focus === null || candles.length === 0 || focused.current === key || !chart.current) return;
    const index = candles.findIndex((k) => toSeconds(k.time) === focus);
    if (index === -1) return;
    focused.current = key;
    chart.current.timeScale().setVisibleLogicalRange({ from: index - 60, to: index + 30 });
  }, [focus, candles, interval]);

  return <div className="chart" ref={box} role="img" aria-label={label} />;
}

/** Enough decimals for the instrument: 2 for stocks, 5 for EUR/USD, more for tiny crypto prices. */
function priceFormat(candles: Candle[]) {
  const last = candles.at(-1)?.close ?? 1;
  const precision = last >= 1000 ? 2 : last >= 10 ? 3 : last >= 1 ? 5 : 8;
  return { type: "price" as const, precision, minMove: 10 ** -precision };
}
