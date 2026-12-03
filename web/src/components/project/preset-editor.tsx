import { FlaskConical, Loader2 } from "lucide-react";
import { Link } from "@tanstack/react-router";
import { useState, type ReactNode } from "react";
import { toast } from "sonner";

import { Field } from "@/components/common";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { useT } from "@/i18n/react";
import { errorMessage, isApiError } from "@/lib/api";
import { useSavePresetVersion } from "@/lib/queries";
import { FILE_FORMATS, type FileParams, type ImageParams, type Preset, type VideoParams } from "@/lib/types";

type Params = ImageParams | VideoParams | FileParams;
type Obj = Record<string, unknown>;

function clone<T>(v: T): T {
  return JSON.parse(JSON.stringify(v)) as T;
}

/** Immutable nested set: setIn(obj, ["video","crf"], 24). */
function setIn(root: Obj, path: string[], value: unknown): Obj {
  const next = clone(root);
  let cur = next;
  for (const k of path.slice(0, -1)) {
    const child = cur[k];
    cur[k] = child && typeof child === "object" && !Array.isArray(child) ? child : {};
    cur = cur[k] as Obj;
  }
  cur[path[path.length - 1]!] = value;
  return next;
}

function getIn(root: Obj, path: string[]): unknown {
  let cur: unknown = root;
  for (const k of path) {
    if (!cur || typeof cur !== "object") return undefined;
    cur = (cur as Obj)[k];
  }
  return cur;
}

function NumberInput({
  id,
  value,
  onChange,
  min,
  max,
  step,
  suffix,
}: {
  id: string;
  value: unknown;
  onChange: (v: number | undefined) => void;
  min?: number;
  max?: number;
  step?: number;
  suffix?: string;
}) {
  return (
    <div className="relative">
      <Input
        id={id}
        type="number"
        inputMode="decimal"
        min={min}
        max={max}
        step={step}
        value={typeof value === "number" && Number.isFinite(value) ? value : ""}
        onChange={(e) => onChange(e.target.value === "" ? undefined : Number(e.target.value))}
        className={suffix ? "pr-12" : undefined}
      />
      {suffix && <span className="pointer-events-none absolute inset-y-0 right-3 flex items-center text-xs text-muted-foreground">{suffix}</span>}
    </div>
  );
}

function SwitchRow({ id, label, hint, checked, onChange }: { id: string; label: string; hint?: string; checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <div className="flex items-center justify-between gap-4 rounded-md border px-3 py-2">
      <label htmlFor={id} className="min-w-0 text-sm">
        <span className="font-medium">{label}</span>
        {hint && <span className="block text-xs text-muted-foreground">{hint}</span>}
      </label>
      <Switch id={id} checked={checked} onCheckedChange={onChange} />
    </div>
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="grid gap-3">
      <h3 className="border-b pb-1 text-xs font-semibold uppercase tracking-wide text-muted-foreground">{title}</h3>
      {children}
    </section>
  );
}

function SelectField({ id, value, onChange, options }: { id: string; value: string; onChange: (v: string) => void; options: { value: string; label: string }[] }) {
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger id={id} className="w-full min-w-0 max-w-full">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {options.map((o) => (
          <SelectItem key={o.value} value={o.value}>
            {o.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

/** Poster / document thumbnail encodings: unset (AVIF + WebP), AVIF only or WebP only. */
function DerivedFormatsField({ id, path, draft, set }: { id: string; path: string[]; draft: Obj; set: (path: string[], v: unknown) => void }) {
  const t = useT();
  const cur = getIn(draft, path);
  const list = Array.isArray(cur) ? (cur as string[]) : [];
  const value = list.length === 1 ? (list[0] ?? "both") : "both";
  return (
    <Field label={t("presets.ed.derivedFormats")} htmlFor={id} hint={t("presets.ed.derivedFormatsHint")}>
      <SelectField
        id={id}
        value={value}
        onChange={(v) => set(path, v === "both" ? undefined : [v])}
        options={[
          { value: "both", label: t("presets.ed.formatsBoth") },
          { value: "avif", label: t("presets.ed.formatsAvif") },
          { value: "webp", label: t("presets.ed.formatsWebp") },
        ]}
      />
    </Field>
  );
}

const X264 = ["ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower"];

function ImageForm({ draft, set, err }: { draft: Obj; set: (path: string[], v: unknown) => void; err: (...keys: string[]) => string | undefined }) {
  const t = useT();
  const q = (getIn(draft, ["quality"]) ?? {}) as Obj;
  const mode = typeof q.mode === "string" ? q.mode : "budget";
  const outputs = Array.isArray(draft.outputs) ? (draft.outputs as Obj[]) : [];
  const has = (f: string) => outputs.some((o) => o.format === f);
  const toggleFormat = (f: string, on: boolean) => {
    const rest = outputs.filter((o) => o.format !== f);
    set(["outputs"], on ? [...outputs, { name: "main", format: f }].sort((a) => (a.format === "avif" ? -1 : 1)) : rest);
  };
  const side = getIn(draft, ["resize", "maxWidth"]);
  const setSide = (v: number | undefined) => {
    set(["resize", "maxWidth"], v);
    set(["resize", "maxHeight"], v);
  };
  const wm = (getIn(draft, ["watermark"]) ?? null) as Obj | null;
  const wmMode = wm ? (typeof wm.image === "string" && wm.image ? "image" : "text") : "off";
  const setWatermarkMode = (nextMode: string) => {
    if (nextMode === "off") {
      set(["watermark"], undefined);
      return;
    }
    const base = {
      position: typeof wm?.position === "string" && wm.position ? wm.position : "bottom-right",
      opacity: typeof wm?.opacity === "number" && wm.opacity > 0 ? wm.opacity : 0.35,
      scale: typeof wm?.scale === "number" && wm.scale > 0 ? wm.scale : 0.25,
      margin: typeof wm?.margin === "number" && wm.margin > 0 ? wm.margin : 0.04,
    };
    if (nextMode === "image") {
      set(["watermark"], { ...base, image: typeof wm?.image === "string" ? wm.image : "" });
    } else {
      set(["watermark"], {
        ...base,
        text: typeof wm?.text === "string" ? wm.text : "",
        color: typeof wm?.color === "string" && wm.color ? wm.color : "#FFFFFF",
        font: typeof wm?.font === "string" && wm.font ? wm.font : "Sans Bold",
      });
    }
  };
  const onPickWatermarkFile = (file: File | undefined) => {
    if (!file) return;
    if (file.size > 512 * 1024) {
      toast.error(t("presets.ed.watermarkTooLarge"));
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      if (typeof reader.result === "string") {
        set(["watermark", "image"], reader.result);
      }
    };
    reader.readAsDataURL(file);
  };

  return (
    <>
      <Section title={t("presets.ed.size")}>
        <div className="grid grid-cols-2 gap-3 [&>*]:min-w-0">
          <Field label={t("presets.ed.maxSide")} htmlFor="pe-side" hint={t("presets.ed.maxSideHint")} error={err("resize")}>
            <NumberInput id="pe-side" value={side} onChange={setSide} min={16} max={8192} step={16} suffix="px" />
          </Field>
          <Field label={t("presets.ed.fit")} htmlFor="pe-fit">
            <SelectField
              id="pe-fit"
              value={String(getIn(draft, ["resize", "fit"]) ?? "inside")}
              onChange={(v) => set(["resize", "fit"], v)}
              options={[
                { value: "inside", label: t("presets.ed.fitInside") },
                { value: "cover", label: t("presets.ed.fitCover") },
              ]}
            />
          </Field>
        </div>
        <SwitchRow id="pe-gray" label={t("presets.ed.grayscale")} checked={getIn(draft, ["color", "grayscale"]) === true} onChange={(v) => set(["color", "grayscale"], v)} />
        <SwitchRow id="pe-norm" label={t("presets.ed.normalise")} hint={t("presets.ed.normaliseHint")} checked={getIn(draft, ["color", "normalise"]) === true} onChange={(v) => set(["color", "normalise"], v)} />
      </Section>

      <Section title={t("presets.ed.quality")}>
        <Field label={t("presets.ed.strategy")} htmlFor="pe-qmode" error={err("quality.mode")}>
          <SelectField
            id="pe-qmode"
            value={mode}
            onChange={(v) => set(["quality", "mode"], v)}
            options={[
              { value: "budget", label: t("presets.ed.stratBudget") },
              { value: "ssim", label: t("presets.ed.stratSsim") },
              { value: "fixed", label: t("presets.ed.stratFixed") },
            ]}
          />
        </Field>
        {mode === "budget" && (
          <Field label={t("presets.ed.maxSize")} htmlFor="pe-maxbytes" hint={t("presets.ed.maxSizeHint")} error={err("quality.maxBytes")}>
            <NumberInput
              id="pe-maxbytes"
              value={typeof q.maxBytes === "number" ? Math.round((q.maxBytes / 1024) * 10) / 10 : undefined}
              onChange={(v) => set(["quality", "maxBytes"], v === undefined ? undefined : Math.round(v * 1024))}
              min={1}
              max={10240}
              suffix="KB"
            />
          </Field>
        )}
        {mode === "ssim" && (
          <Field label="Target SSIM" htmlFor="pe-target" hint={t("presets.ed.ssimHint")} error={err("quality.target")}>
            <NumberInput id="pe-target" value={q.target} onChange={(v) => set(["quality", "target"], v)} min={0.9} max={0.999} step={0.001} />
          </Field>
        )}
        {mode === "fixed" ? (
          <Field label={t("presets.ed.qualityQ")} htmlFor="pe-q" hint="1–100" error={err("quality.q")}>
            <NumberInput id="pe-q" value={q.q} onChange={(v) => set(["quality", "q"], v)} min={1} max={100} />
          </Field>
        ) : (
          <div className="grid grid-cols-2 gap-3 [&>*]:min-w-0">
            <Field label="q min" htmlFor="pe-qmin" hint={t("presets.ed.qMinHint")}>
              <NumberInput id="pe-qmin" value={q.qMin} onChange={(v) => set(["quality", "qMin"], v)} min={1} max={100} />
            </Field>
            <Field label="q max" htmlFor="pe-qmax" hint={t("presets.ed.qMaxHint")}>
              <NumberInput id="pe-qmax" value={q.qMax} onChange={(v) => set(["quality", "qMax"], v)} min={1} max={100} />
            </Field>
          </div>
        )}
      </Section>

      <Section title={t("presets.ed.outputs")}>
        <SwitchRow id="pe-avif" label="AVIF" hint={t("presets.ed.avifHint")} checked={has("avif")} onChange={(v) => toggleFormat("avif", v)} />
        <SwitchRow id="pe-webp" label="WebP" hint={t("presets.ed.webpHint")} checked={has("webp")} onChange={(v) => toggleFormat("webp", v)} />
        {err("outputs") && <p className="text-xs text-destructive">{err("outputs")}</p>}
        <SwitchRow id="pe-th" label="ThumbHash" hint={t("presets.ed.thumbhashHint")} checked={getIn(draft, ["placeholder", "thumbhash"]) === true} onChange={(v) => set(["placeholder", "thumbhash"], v)} />
        <SwitchRow id="pe-dc" label={t("presets.ed.dominant")} checked={getIn(draft, ["placeholder", "dominantColor"]) === true} onChange={(v) => set(["placeholder", "dominantColor"], v)} />
        <SwitchRow id="pe-retain" label={t("presets.ed.retain")} hint={t("presets.ed.retainHint")} checked={draft.retainOriginal === true} onChange={(v) => set(["retainOriginal"], v)} />
      </Section>

      <Section title={t("presets.ed.watermark")}>
        <Field label={t("presets.ed.watermarkMode")} htmlFor="pe-wmmode" error={err("watermark")}>
          <SelectField
            id="pe-wmmode"
            value={wmMode}
            onChange={setWatermarkMode}
            options={[
              { value: "off", label: t("presets.ed.watermarkOff") },
              { value: "text", label: t("presets.ed.watermarkText") },
              { value: "image", label: t("presets.ed.watermarkImage") },
            ]}
          />
        </Field>
        {wmMode === "text" && (
          <>
            <Field label={t("presets.ed.watermarkTextValue")} htmlFor="pe-wmtext">
              <Input
                id="pe-wmtext"
                value={typeof wm?.text === "string" ? wm.text : ""}
                placeholder="© Acme"
                maxLength={200}
                onChange={(e) => set(["watermark", "text"], e.target.value)}
              />
            </Field>
            <div className="grid grid-cols-2 gap-3 [&>*]:min-w-0">
              <Field label={t("presets.ed.watermarkColor")} htmlFor="pe-wmcolor">
                <Input
                  id="pe-wmcolor"
                  value={typeof wm?.color === "string" ? wm.color : "#FFFFFF"}
                  placeholder="#FFFFFF"
                  className="font-mono"
                  onChange={(e) => set(["watermark", "color"], e.target.value)}
                />
              </Field>
              <Field label={t("presets.ed.watermarkFont")} htmlFor="pe-wmfont">
                <Input
                  id="pe-wmfont"
                  value={typeof wm?.font === "string" ? wm.font : "Sans Bold"}
                  placeholder="Sans Bold"
                  maxLength={80}
                  onChange={(e) => set(["watermark", "font"], e.target.value)}
                />
              </Field>
            </div>
          </>
        )}
        {wmMode === "image" && (
          <Field label={t("presets.ed.watermarkLogo")} htmlFor="pe-wmimg" hint={t("presets.ed.watermarkLogoHint")}>
            <div className="grid gap-2">
              <Input
                id="pe-wmimg"
                type="file"
                accept="image/png,image/webp,image/jpeg"
                onChange={(e) => onPickWatermarkFile(e.target.files?.[0])}
              />
              {typeof wm?.image === "string" && wm.image && (
                <div className="flex items-center gap-3 rounded-md border bg-muted/40 p-2">
                  <img src={wm.image} alt="" className="h-10 max-w-28 object-contain" />
                  <Button type="button" variant="ghost" size="sm" onClick={() => set(["watermark", "image"], "")}>
                    {t("presets.ed.watermarkClear")}
                  </Button>
                </div>
              )}
            </div>
          </Field>
        )}
        {wmMode !== "off" && (
          <div className="grid grid-cols-2 gap-3 [&>*]:min-w-0">
            <Field label={t("presets.ed.watermarkPos")} htmlFor="pe-wmpos">
              <SelectField
                id="pe-wmpos"
                value={typeof wm?.position === "string" && wm.position ? wm.position : "bottom-right"}
                onChange={(v) => set(["watermark", "position"], v)}
                options={[
                  { value: "bottom-right", label: t("presets.ed.wmPosBottomRight") },
                  { value: "bottom-left", label: t("presets.ed.wmPosBottomLeft") },
                  { value: "top-right", label: t("presets.ed.wmPosTopRight") },
                  { value: "top-left", label: t("presets.ed.wmPosTopLeft") },
                  { value: "center", label: t("presets.ed.wmPosCenter") },
                  { value: "tile", label: t("presets.ed.wmPosTile") },
                ]}
              />
            </Field>
            <Field label={t("presets.ed.watermarkOpacity")} htmlFor="pe-wmop">
              <NumberInput
                id="pe-wmop"
                value={typeof wm?.opacity === "number" ? Math.round(wm.opacity * 100) : 35}
                onChange={(v) => set(["watermark", "opacity"], v === undefined ? undefined : Math.max(1, Math.min(100, v)) / 100)}
                min={5}
                max={100}
                suffix="%"
              />
            </Field>
            <Field label={t("presets.ed.watermarkScale")} htmlFor="pe-wmscale">
              <NumberInput
                id="pe-wmscale"
                value={typeof wm?.scale === "number" ? Math.round(wm.scale * 100) : 25}
                onChange={(v) => set(["watermark", "scale"], v === undefined ? undefined : Math.max(5, Math.min(100, v)) / 100)}
                min={5}
                max={100}
                suffix="%"
              />
            </Field>
            <Field label={t("presets.ed.watermarkMargin")} htmlFor="pe-wmmargin">
              <NumberInput
                id="pe-wmmargin"
                value={typeof wm?.margin === "number" ? Math.round(wm.margin * 100) : 4}
                onChange={(v) => set(["watermark", "margin"], v === undefined ? undefined : Math.max(0, Math.min(25, v)) / 100)}
                min={0}
                max={25}
                suffix="%"
              />
            </Field>
          </div>
        )}
      </Section>
    </>
  );
}

function VideoForm({ draft, set, err }: { draft: Obj; set: (path: string[], v: unknown) => void; err: (...keys: string[]) => string | undefined }) {
  const t = useT();
  const str = (path: string[], fallback: string) => {
    const v = getIn(draft, path);
    return typeof v === "string" && v ? v : fallback;
  };
  const text = (id: string, path: string[], placeholder: string) => (
    <Input id={id} value={str(path, "")} placeholder={placeholder} onChange={(e) => set(path, e.target.value.trim())} className="font-mono" />
  );
  return (
    <>
      <Section title={t("presets.ed.video")}>
        <div className="grid grid-cols-2 items-start gap-3 [&>*]:min-w-0">
          <Field label={t("presets.ed.codec")} htmlFor="pe-codec" hint={str(["video", "codec"], "h264") === "av1" ? t("presets.ed.codecAv1Hint") : t("presets.ed.codecH264Hint")} error={err("video.codec")}>
            <SelectField
              id="pe-codec"
              value={str(["video", "codec"], "h264")}
              onChange={(v) => set(["video", "codec"], v)}
              options={[
                { value: "h264", label: "H.264" },
                { value: "av1", label: "AV1 (SVT-AV1)" },
              ]}
            />
          </Field>
          <Field label={t("presets.ed.maxWidth")} htmlFor="pe-vw" hint={t("presets.ed.maxWidthHint")} error={err("video.maxWidth")}>
            <NumberInput id="pe-vw" value={getIn(draft, ["video", "maxWidth"])} onChange={(v) => set(["video", "maxWidth"], v)} min={160} max={4096} step={2} suffix="px" />
          </Field>
          <Field label={t("presets.ed.frameRate")} htmlFor="pe-fps" hint="1–60" error={err("video.fps")}>
            <NumberInput id="pe-fps" value={getIn(draft, ["video", "fps"])} onChange={(v) => set(["video", "fps"], v)} min={1} max={60} suffix="fps" />
          </Field>
          <Field label="CRF" htmlFor="pe-crf" hint={str(["video", "codec"], "h264") === "av1" ? t("presets.ed.crfHintAv1") : t("presets.ed.crfHint")} error={err("video.crf")}>
            <NumberInput id="pe-crf" value={getIn(draft, ["video", "crf"])} onChange={(v) => set(["video", "crf"], v)} min={14} max={str(["video", "codec"], "h264") === "av1" ? 63 : 40} />
          </Field>
          <Field label={t("presets.ed.x264")} htmlFor="pe-x264" hint={t("presets.ed.x264Hint")}>
            <SelectField id="pe-x264" value={str(["video", "preset"], "slow")} onChange={(v) => set(["video", "preset"], v)} options={X264.map((v) => ({ value: v, label: v }))} />
          </Field>
          <Field label={t("presets.ed.maxBitrate")} htmlFor="pe-maxrate" hint={t("presets.ed.maxBitrateHint")} error={err("video.maxrate")}>
            {text("pe-maxrate", ["video", "maxrate"], "1200k")}
          </Field>
          <Field label={t("presets.ed.bufSize")} htmlFor="pe-bufsize" hint={t("presets.ed.bufSizeHint")} error={err("video.bufsize")}>
            {text("pe-bufsize", ["video", "bufsize"], "2400k")}
          </Field>
        </div>
        <Field label={t("presets.ed.hw")} htmlFor="pe-hw" error={err("video.hw")}>
          <SelectField
            id="pe-hw"
            value={str(["video", "hw"], "auto")}
            onChange={(v) => set(["video", "hw"], v)}
            options={[
              { value: "auto", label: t("presets.ed.hwAuto") },
              { value: "vaapi", label: "VAAPI" },
              { value: "off", label: t("presets.ed.hwOff") },
            ]}
          />
        </Field>
      </Section>

      <Section title={t("presets.ed.audio")}>
        <div className="grid grid-cols-3 gap-3">
          <Field label={t("presets.ed.bitrate")} htmlFor="pe-abr" error={err("audio.bitrate")}>
            {text("pe-abr", ["audio", "bitrate"], "96k")}
          </Field>
          <Field label={t("presets.ed.channels")} htmlFor="pe-ach" error={err("audio.channels")}>
            <SelectField
              id="pe-ach"
              value={String(getIn(draft, ["audio", "channels"]) ?? 2)}
              onChange={(v) => set(["audio", "channels"], Number(v))}
              options={[
                { value: "1", label: t("presets.ed.mono") },
                { value: "2", label: t("presets.ed.stereo") },
              ]}
            />
          </Field>
          <Field label={t("presets.ed.sampleRate")} htmlFor="pe-asr">
            <SelectField
              id="pe-asr"
              value={String(getIn(draft, ["audio", "sampleRate"]) ?? 44100)}
              onChange={(v) => set(["audio", "sampleRate"], Number(v))}
              options={[
                { value: "44100", label: "44.1 kHz" },
                { value: "48000", label: "48 kHz" },
              ]}
            />
          </Field>
        </div>
      </Section>

      <Section title={t("presets.ed.output")}>
        <Field label={t("presets.ed.posterMax")} htmlFor="pe-poster" hint={t("presets.ed.posterHint")}>
          <NumberInput
            id="pe-poster"
            value={typeof getIn(draft, ["poster", "maxBytes"]) === "number" ? Math.round(((getIn(draft, ["poster", "maxBytes"]) as number) / 1024) * 10) / 10 : undefined}
            onChange={(v) => set(["poster", "maxBytes"], v === undefined ? undefined : Math.round(v * 1024))}
            min={1}
            max={1024}
            suffix="KB"
          />
        </Field>
        <DerivedFormatsField id="pe-pformats" path={["poster", "formats"]} draft={draft} set={set} />
        <SwitchRow id="pe-hls" label="HLS" hint={t("presets.ed.hlsHint")} checked={draft.hls === true} onChange={(v) => set(["hls"], v)} />
        <SwitchRow id="pe-vretain" label={t("presets.ed.retain")} hint={t("presets.ed.retainHint")} checked={draft.retainOriginal === true} onChange={(v) => set(["retainOriginal"], v)} />
      </Section>
    </>
  );
}

const AUDIO_CONTAINER: Record<string, string> = { opus: "webm", aac: "m4a", flac: "flac" };

function AudioForm({ draft, set, err }: { draft: Obj; set: (path: string[], v: unknown) => void; err: (...keys: string[]) => string | undefined }) {
  const t = useT();
  const outputs = Array.isArray(draft.outputs) ? (draft.outputs as Obj[]) : [];
  const main = outputs[0] ?? {};
  const codec = String(main.codec ?? "opus");
  const setOut = (patch: Obj) => set(["outputs"], [{ ...main, ...patch }, ...outputs.slice(1)]);
  const loudMode = String(getIn(draft, ["loudness", "mode"]) ?? "measure");
  const waveOn = !!getIn(draft, ["waveform"]);
  const coverOn = !!getIn(draft, ["cover"]);
  const mb = (path: string[]) => {
    const v = getIn(draft, path);
    return typeof v === "number" ? Math.round(v / (1 << 20)) : undefined;
  };
  const minutes = (path: string[]) => {
    const v = getIn(draft, path);
    return typeof v === "number" ? Math.round(v / 60) : undefined;
  };
  return (
    <>
      <Section title={t("audio.ed.output")}>
        <Field label={t("audio.ed.codec")} htmlFor="pe-acodec" hint={t("audio.ed.codecHint")} error={err("outputs")}>
          <SelectField
            id="pe-acodec"
            value={codec}
            onChange={(v) => setOut({ codec: v, container: AUDIO_CONTAINER[v] ?? "webm", ...(v === "flac" ? { bitrate: undefined, monoBitrate: undefined } : {}) })}
            options={[
              { value: "opus", label: "Opus (WebM)" },
              { value: "aac", label: "AAC (M4A)" },
              { value: "flac", label: "FLAC" },
            ]}
          />
        </Field>
        {codec !== "flac" && (
          <div className="grid grid-cols-2 items-start gap-3 [&>*]:min-w-0">
            <Field label={t("audio.ed.bitrate")} htmlFor="pe-abitrate" hint={t("audio.ed.bitrateHint")}>
              <Input id="pe-abitrate" value={String(main.bitrate ?? "")} placeholder="96k" onChange={(e) => setOut({ bitrate: e.target.value })} />
            </Field>
            <Field label={t("audio.ed.monoBitrate")} htmlFor="pe-amono">
              <Input id="pe-amono" value={String(main.monoBitrate ?? "")} placeholder="48k" onChange={(e) => setOut({ monoBitrate: e.target.value })} />
            </Field>
          </div>
        )}
        <Field label={t("audio.ed.channels")} htmlFor="pe-ach" error={err("channels")}>
          <SelectField
            id="pe-ach"
            value={String(draft.channels ?? "auto")}
            onChange={(v) => set(["channels"], v)}
            options={[
              { value: "auto", label: t("audio.ed.chAuto") },
              { value: "mono", label: t("audio.ed.chMono") },
              { value: "stereo", label: t("audio.ed.chStereo") },
              { value: "source", label: t("audio.ed.chSource") },
            ]}
          />
        </Field>
        <SwitchRow id="pe-apass" label={t("audio.ed.passthrough")} hint={t("audio.ed.passthroughHint")} checked={draft.passthrough === true} onChange={(v) => set(["passthrough"], v)} />
        <Field label={t("audio.ed.minSavings")} htmlFor="pe-amin" error={err("minSavingsPercent")}>
          <NumberInput id="pe-amin" value={draft.minSavingsPercent} onChange={(v) => set(["minSavingsPercent"], v)} min={0} max={90} suffix="%" />
        </Field>
      </Section>

      <Section title={t("audio.ed.loudness")}>
        <Field label={t("audio.ed.loudness")} htmlFor="pe-aloud" error={err("loudness")}>
          <SelectField
            id="pe-aloud"
            value={loudMode}
            onChange={(v) => {
              set(["loudness", "mode"], v);
              if (v === "normalize" && typeof getIn(draft, ["loudness", "targetLufs"]) !== "number") set(["loudness", "targetLufs"], -16);
            }}
            options={[
              { value: "measure", label: t("audio.ed.loudMeasure") },
              { value: "normalize", label: t("audio.ed.loudNormalize") },
            ]}
          />
        </Field>
        {loudMode === "normalize" && (
          <Field label={t("audio.ed.target")} htmlFor="pe-alufs" error={err("loudness.targetLufs")}>
            <NumberInput id="pe-alufs" value={getIn(draft, ["loudness", "targetLufs"])} onChange={(v) => set(["loudness", "targetLufs"], v)} min={-30} max={-5} step={0.5} suffix="LUFS" />
          </Field>
        )}
      </Section>

      <Section title={t("audio.ed.tags")}>
        <SelectField
          id="pe-atags"
          value={String(draft.tags ?? "music")}
          onChange={(v) => set(["tags"], v)}
          options={[
            { value: "music", label: t("audio.ed.tagsMusic") },
            { value: "strip", label: t("audio.ed.tagsStrip") },
          ]}
        />
        <SwitchRow
          id="pe-awave"
          label={t("audio.ed.waveform")}
          hint={t("audio.ed.waveformHint")}
          checked={waveOn}
          onChange={(v) => set(["waveform"], v ? { bins: 800, previewBins: 64 } : undefined)}
        />
        <SwitchRow
          id="pe-acover"
          label={t("audio.ed.cover")}
          hint={t("audio.ed.coverHint")}
          checked={coverOn}
          onChange={(v) => set(["cover"], v ? { maxSide: 512, maxBytes: 20480 } : undefined)}
        />
      </Section>

      <Section title={t("presets.ed.fileInput")}>
        <div className="grid grid-cols-2 items-start gap-3 [&>*]:min-w-0">
          <Field label={t("audio.ed.maxInput")} htmlFor="pe-amaxin" error={err("limits.maxInputBytes")}>
            <NumberInput id="pe-amaxin" value={mb(["limits", "maxInputBytes"])} onChange={(v) => set(["limits", "maxInputBytes"], v === undefined ? undefined : Math.round(v * (1 << 20)))} min={1} max={5120} suffix="MB" />
          </Field>
          <Field label={t("audio.ed.maxDuration")} htmlFor="pe-amaxdur" error={err("limits.maxDurationSec")}>
            <NumberInput id="pe-amaxdur" value={minutes(["limits", "maxDurationSec"])} onChange={(v) => set(["limits", "maxDurationSec"], v === undefined ? undefined : Math.round(v * 60))} min={1} max={360} suffix="min" />
          </Field>
        </div>
      </Section>
    </>
  );
}

function FileForm({ draft, set, err }: { draft: Obj; set: (path: string[], v: unknown) => void; err: (...keys: string[]) => string | undefined }) {
  const t = useT();
  const strategy = String(getIn(draft, ["optimize", "strategy"]) ?? "none");
  const thumbOn = getIn(draft, ["thumbnail", "enabled"]) === true;
  const textOn = getIn(draft, ["text", "enabled"]) === true;
  const accept = Array.isArray(getIn(draft, ["limits", "accept"])) ? (getIn(draft, ["limits", "accept"]) as string[]) : [];
  const maxIn = getIn(draft, ["limits", "maxInputBytes"]);
  const toggleFormat = (f: string, on: boolean) => {
    const rest = accept.filter((a) => a !== f);
    set(["limits", "accept"], on ? FILE_FORMATS.filter((x) => x === f || rest.includes(x)) : rest);
  };
  const kb = (path: string[]) => {
    const v = getIn(draft, path);
    return typeof v === "number" ? Math.round((v / 1024) * 10) / 10 : undefined;
  };
  return (
    <>
      <Section title={t("presets.ed.fileOptimize")}>
        <Field label={t("presets.ed.strategy")} htmlFor="pe-fstrat" hint={t("presets.ed.fileStrategyHint")} error={err("optimize.strategy")}>
          <SelectField
            id="pe-fstrat"
            value={strategy}
            onChange={(v) => {
              set(["optimize", "strategy"], v);
              if (v === "downsample") {
                if (typeof getIn(draft, ["optimize", "imageDpi"]) !== "number") set(["optimize", "imageDpi"], 150);
                if (typeof getIn(draft, ["optimize", "jpegQuality"]) !== "number") set(["optimize", "jpegQuality"], 75);
              }
            }}
            options={[
              { value: "none", label: t("presets.ed.fileStratNone") },
              { value: "lossless", label: t("presets.ed.fileStratLossless") },
              { value: "downsample", label: t("presets.ed.fileStratDownsample") },
            ]}
          />
        </Field>
        {strategy === "downsample" && (
          <div className="grid grid-cols-2 items-start gap-3 [&>*]:min-w-0">
            <Field label={t("presets.ed.fileDpi")} htmlFor="pe-fdpi" hint={t("presets.ed.fileDpiHint")} error={err("optimize.imageDpi")}>
              <NumberInput id="pe-fdpi" value={getIn(draft, ["optimize", "imageDpi"])} onChange={(v) => set(["optimize", "imageDpi"], v)} min={36} max={600} suffix="dpi" />
            </Field>
            <Field label={t("presets.ed.fileJpeg")} htmlFor="pe-fjpeg" hint={t("presets.ed.fileJpegHint")} error={err("optimize.jpegQuality")}>
              <NumberInput id="pe-fjpeg" value={getIn(draft, ["optimize", "jpegQuality"])} onChange={(v) => set(["optimize", "jpegQuality"], v)} min={10} max={100} />
            </Field>
          </div>
        )}
        <SwitchRow id="pe-flin" label={t("presets.ed.fileLinearize")} hint={t("presets.ed.fileLinearizeHint")} checked={getIn(draft, ["optimize", "linearize"]) === true} onChange={(v) => set(["optimize", "linearize"], v)} />
        <Field label={t("presets.ed.fileMinSavings")} htmlFor="pe-fmin" hint={t("presets.ed.fileMinSavingsHint")} error={err("optimize.minSavingsPercent")}>
          <NumberInput id="pe-fmin" value={getIn(draft, ["optimize", "minSavingsPercent"])} onChange={(v) => set(["optimize", "minSavingsPercent"], v)} min={0} max={90} suffix="%" />
        </Field>
      </Section>

      <Section title={t("presets.ed.fileThumb")}>
        <SwitchRow id="pe-fthumb" label={t("presets.ed.fileThumbEnabled")} hint={t("presets.ed.fileThumbEnabledHint")} checked={thumbOn} onChange={(v) => set(["thumbnail", "enabled"], v)} />
        {thumbOn && (
          <div className="grid grid-cols-2 items-start gap-3 [&>*]:min-w-0">
            <Field label={t("presets.ed.fileThumbSide")} htmlFor="pe-fside" hint={t("presets.ed.fileThumbSideHint")} error={err("thumbnail.maxSide")}>
              <NumberInput id="pe-fside" value={getIn(draft, ["thumbnail", "maxSide"])} onChange={(v) => set(["thumbnail", "maxSide"], v)} min={96} max={2048} step={16} suffix="px" />
            </Field>
            <Field label={t("presets.ed.fileThumbKb")} htmlFor="pe-fkb" hint={t("presets.ed.fileThumbKbHint")} error={err("thumbnail.maxBytes")}>
              <NumberInput id="pe-fkb" value={kb(["thumbnail", "maxBytes"])} onChange={(v) => set(["thumbnail", "maxBytes"], v === undefined ? undefined : Math.round(v * 1024))} min={1} max={1024} suffix="KB" />
            </Field>
            <DerivedFormatsField id="pe-tformats" path={["thumbnail", "formats"]} draft={draft} set={set} />
          </div>
        )}
      </Section>

      <Section title={t("presets.ed.fileText")}>
        <SwitchRow
          id="pe-ftext"
          label={t("presets.ed.fileTextEnabled")}
          hint={t("presets.ed.fileTextEnabledHint")}
          checked={textOn}
          onChange={(v) => {
            set(["text", "enabled"], v);
            if (v && typeof getIn(draft, ["text", "maxBytes"]) !== "number") {
              set(["text", "maxBytes"], 2 * 1024 * 1024);
            }
          }}
        />
        {textOn && (
          <Field label={t("presets.ed.fileTextKb")} htmlFor="pe-ftextkb" hint={t("presets.ed.fileTextKbHint")} error={err("text.maxBytes")}>
            <NumberInput
              id="pe-ftextkb"
              value={kb(["text", "maxBytes"])}
              onChange={(v) => set(["text", "maxBytes"], v === undefined ? undefined : Math.round(v * 1024))}
              min={1}
              max={10240}
              suffix="KB"
            />
          </Field>
        )}
      </Section>

      <Section title={t("presets.ed.fileInput")}>
        <Field label={t("presets.ed.fileMaxInput")} htmlFor="pe-fmax" hint={t("presets.ed.fileMaxInputHint")} error={err("limits.maxInputBytes")}>
          <NumberInput
            id="pe-fmax"
            value={typeof maxIn === "number" ? Math.round((maxIn / 1048576) * 10) / 10 : undefined}
            onChange={(v) => set(["limits", "maxInputBytes"], v === undefined ? undefined : Math.round(v * 1048576))}
            min={1}
            max={5120}
            suffix="MB"
          />
        </Field>
        <fieldset className="grid gap-2" aria-describedby="pe-faccept-hint">
          <legend className="mb-1 text-sm font-medium">{t("presets.ed.fileAccept")}</legend>
          <div className="grid grid-cols-3 gap-2 sm:grid-cols-5">
            {FILE_FORMATS.map((f) => (
              <label key={f} htmlFor={`pe-fmt-${f}`} className="flex items-center gap-2 rounded-md border px-2 py-1.5 font-mono text-xs uppercase">
                <input id={`pe-fmt-${f}`} type="checkbox" className="size-4 accent-[var(--color-brand)]" checked={accept.includes(f)} onChange={(e) => toggleFormat(f, e.target.checked)} />
                {f}
              </label>
            ))}
          </div>
          <p id="pe-faccept-hint" className="text-xs text-muted-foreground">
            {t("presets.ed.fileAcceptHint")}
          </p>
          {err("limits.accept") && <p className="text-xs text-destructive">{err("limits.accept")}</p>}
        </fieldset>
        <SwitchRow id="pe-fretain" label={t("presets.ed.retain")} hint={t("presets.ed.retainHint")} checked={draft.retainOriginal === true} onChange={(v) => set(["retainOriginal"], v)} />
      </Section>
    </>
  );
}

export function PresetEditor({
  projectId,
  preset,
  open,
  onOpenChange,
}: {
  projectId: string;
  preset: Preset | null;
  open: boolean;
  onOpenChange: (o: boolean) => void;
}) {
  const t = useT();
  const save = useSavePresetVersion(projectId);
  const [draft, setDraft] = useState<Obj>({});
  const [loaded, setLoaded] = useState<string | null>(null);

  // Re-seed the draft whenever a different preset version is opened.
  const key = preset ? `${preset.id}:${preset.current_version}:${open}` : null;
  if (preset && open && key !== loaded) {
    setLoaded(key);
    setDraft(clone(preset.params as Obj));
    save.reset();
  }

  const set = (path: string[], v: unknown) => setDraft((d) => setIn(d, path, v));
  const serverMsg = isApiError(save.error) ? (save.error.fieldErrors.params ?? save.error.fieldErrors.slug) : undefined;
  const err = (...keys: string[]) => (serverMsg && keys.some((k) => serverMsg.startsWith(k)) ? serverMsg : undefined);
  const isVideo = preset?.kind === "video";
  const isFile = preset?.kind === "file";
  const isAudio = preset?.kind === "audio";

  const onSave = () => {
    if (!preset) return;
    save.mutate(
      { slug: preset.slug, params: draft as unknown as Params },
      {
        onSuccess: (p) => {
          toast.success(t("presets.ed.saved", { slug: p.slug, version: p.current_version }));
          onOpenChange(false);
        },
        onError: (e) =>
          toast.error(t("presets.ed.saveFailed"), {
            description: isApiError(e) ? (e.fieldErrors.params ?? e.fieldErrors.slug ?? errorMessage(e)) : errorMessage(e),
          }),
      },
    );
  };

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="w-full gap-0 sm:max-w-lg">
        <SheetHeader className="border-b">
          <SheetTitle>
            {t("presets.ed.edit")} <span className="font-mono">{preset?.slug}</span>
          </SheetTitle>
          <SheetDescription>
            {t("presets.ed.desc")}
          </SheetDescription>
        </SheetHeader>
        <div className="grid flex-1 content-start gap-6 overflow-y-auto p-4">
          {preset && (isVideo ? <VideoForm draft={draft} set={set} err={err} /> : isAudio ? <AudioForm draft={draft} set={set} err={err} /> : isFile ? <FileForm draft={draft} set={set} err={err} /> : <ImageForm draft={draft} set={set} err={err} />)}
          {serverMsg && (
            <p className="rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive" role="alert">
              {serverMsg}
            </p>
          )}
          {save.isError && !serverMsg && (
            <p className="text-sm text-destructive" role="alert">
              {errorMessage(save.error)}
            </p>
          )}
        </div>
        <SheetFooter className="flex-row flex-wrap items-center justify-between gap-y-2 border-t">
          {!isVideo && !isFile && !isAudio && preset ? (
            <Button variant="ghost" size="sm" asChild>
              <Link to="/playground" search={{ project: projectId, preset: preset.slug }}>
                <FlaskConical /> {t("presets.ed.tryPlayground")}
              </Link>
            </Button>
          ) : (
            <span />
          )}
          <div className="flex gap-2">
            <Button variant="outline" onClick={() => onOpenChange(false)}>
              {t("presets.ed.cancel")}
            </Button>
            <Button onClick={onSave} disabled={save.isPending}>
              {save.isPending && <Loader2 className="animate-spin" />}
              {t("presets.ed.saveVersion")}
            </Button>
          </div>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
