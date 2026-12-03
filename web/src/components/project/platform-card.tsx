import { useQuery } from "@tanstack/react-query";
import { AlertTriangle, Loader2 } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";

import { Field } from "@/components/common";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { useT } from "@/i18n/react";
import { errorMessage, isApiError } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { PLATFORM_ACK_VERSION, canEnablePlatform } from "@/lib/platform";
import { platformQuery, useDisablePlatform, useEnablePlatform, useTakedownPlatform, useUpdateYtDlp, transformLimitsQuery, useSetTransformLimits, usePurgeTransforms } from "@/lib/queries";
import type { Project } from "@/lib/types";
import { useRole } from "@/lib/use-role";

/** Owner opt-in for platform downloads (ADR 0021): warning modal, typed slug, step-up. */
export function PlatformCard({ project }: { project: Project }) {
  const t = useT();
  const { isOwner, canManage } = useRole();
  const { data } = useQuery(platformQuery(project.id));
  const disable = useDisablePlatform(project.id);
  const updateBinary = useUpdateYtDlp(project.id);
  const [open, setOpen] = useState(false);
  const [takedownOpen, setTakedownOpen] = useState(false);

  if (!data) return null;
  return (
    <Card>
      <CardHeader>
        <div className="flex items-center justify-between gap-3">
          <CardTitle className="text-base">{t("platform.title")}</CardTitle>
          <Badge variant={data.enabled ? "default" : "secondary"}>{data.enabled ? t("platform.stateOn") : t("platform.stateOff")}</Badge>
        </div>
        <CardDescription>{t("platform.desc")}</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-3">
        {!data.installed && <p className="text-sm text-muted-foreground">{t("platform.notInstalled")}</p>}
        {data.enabled && (
          <dl className="grid gap-1 text-sm">
            <div>{t("platform.enabledBy", { when: formatDateTime(data.enabled_at), who: data.enabled_by ?? "—" })}</div>
            <div>
              <span className="text-muted-foreground">{t("platform.sites")}: </span>
              {data.sites.join(", ")}
            </div>
            <div>
              <span className="text-muted-foreground">{t("platform.today")}: </span>
              {data.downloads_today} / {data.daily_limit}
            </div>
            {data.version && <div className="text-xs text-muted-foreground">{t("platform.version", { version: data.version })}</div>}
          </dl>
        )}
        <div className="flex items-center justify-end gap-3">
          {!isOwner && !data.enabled && <span className="text-xs text-muted-foreground">{t("platform.ownerOnly")}</span>}
          {data.updatable && (
            <Button variant="outline" disabled={updateBinary.isPending || !isOwner} onClick={() => updateBinary.mutate()}>
              {updateBinary.isPending && <Loader2 className="animate-spin" />}
              {updateBinary.isPending ? t("platform.updating") : t("platform.update")}
            </Button>
          )}
          <Button variant="ghost" disabled={!canManage} onClick={() => setTakedownOpen(true)}>
            {t("platform.takedown")}
          </Button>
          {data.enabled ? (
            <Button variant="outline" disabled={disable.isPending || !isOwner} onClick={() => disable.mutate()}>
              {disable.isPending && <Loader2 className="animate-spin" />}
              {t("platform.disable")}
            </Button>
          ) : (
            <Button disabled={!data.installed || !isOwner} onClick={() => setOpen(true)}>
              {t("platform.enable")}
            </Button>
          )}
        </div>
      </CardContent>
      <EnableDialog project={project} open={open} onOpenChange={setOpen} />
      <TakedownDialog project={project} sites={data.all_sites} open={takedownOpen} onOpenChange={setTakedownOpen} />
    </Card>
  );
}

function EnableDialog({ project, open, onOpenChange }: { project: Project; open: boolean; onOpenChange: (o: boolean) => void }) {
  const t = useT();
  const enable = useEnablePlatform(project.id);
  const [ackTerms, setAckTerms] = useState(false);
  const [ackRights, setAckRights] = useState(false);
  const [typedSlug, setTypedSlug] = useState("");
  const [password, setPassword] = useState("");
  const [totp, setTotp] = useState("");
  const [askTotp, setAskTotp] = useState(false);
  const ok = canEnablePlatform({ ackTerms, ackRights, typedSlug, slug: project.slug, password });

  function reset() {
    setAckTerms(false);
    setAckRights(false);
    setTypedSlug("");
    setPassword("");
    setTotp("");
    setAskTotp(false);
  }

  async function submit() {
    try {
      await enable.mutateAsync({
        ack_version: PLATFORM_ACK_VERSION,
        ack_terms: ackTerms,
        ack_rights: ackRights,
        slug: typedSlug.trim(),
        password,
        totp_code: totp || undefined,
      });
      toast.success(t("platform.enabledToast"));
      reset();
      onOpenChange(false);
    } catch (e) {
      if (isApiError(e, "totp_required")) setAskTotp(true);
      else toast.error(t("platform.enableFailed"), { description: errorMessage(e) });
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (!o) reset();
        onOpenChange(o);
      }}
    >
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <AlertTriangle className="size-5 text-warning" />
            {t("platform.modalTitle")}
          </DialogTitle>
          <DialogDescription>{t("platform.modalIntro")}</DialogDescription>
        </DialogHeader>
        <ul className="list-disc space-y-1.5 pl-5 text-sm">
          <li>{t("platform.risk1")}</li>
          <li>{t("platform.risk2")}</li>
          <li>{t("platform.risk3")}</li>
          <li>{t("platform.risk4")}</li>
        </ul>
        <div className="grid gap-3">
          <label className="flex items-start gap-2 text-sm">
            <Checkbox checked={ackTerms} onCheckedChange={(v) => setAckTerms(v === true)} className="mt-0.5" />
            <span>{t("platform.ackTerms")}</span>
          </label>
          <label className="flex items-start gap-2 text-sm">
            <Checkbox checked={ackRights} onCheckedChange={(v) => setAckRights(v === true)} className="mt-0.5" />
            <span>{t("platform.ackRights")}</span>
          </label>
          <Field label={t("platform.typeSlug", { slug: project.slug })} htmlFor="pl-slug">
            <Input id="pl-slug" value={typedSlug} onChange={(e) => setTypedSlug(e.target.value)} autoComplete="off" className="font-mono" />
          </Field>
          <Field label={t("platform.password")} htmlFor="pl-pass">
            <Input id="pl-pass" type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" />
          </Field>
          {askTotp && (
            <Field label={t("platform.totp")} htmlFor="pl-totp">
              <Input id="pl-totp" inputMode="numeric" value={totp} onChange={(e) => setTotp(e.target.value)} autoComplete="one-time-code" />
            </Field>
          )}
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)}>
            {t("platform.cancel")}
          </Button>
          <Button disabled={!ok || enable.isPending} onClick={() => void submit()}>
            {enable.isPending && <Loader2 className="animate-spin" />}
            {t("platform.confirm")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function TakedownDialog({ project, sites, open, onOpenChange }: { project: Project; sites: string[]; open: boolean; onOpenChange: (o: boolean) => void }) {
  const t = useT();
  const takedown = useTakedownPlatform(project.id);
  const [site, setSite] = useState("");
  const [mediaId, setMediaId] = useState("");
  const [typed, setTyped] = useState("");
  const ok = site !== "" && typed.trim() === site;

  function close(o: boolean) {
    if (!o) {
      setSite("");
      setMediaId("");
      setTyped("");
    }
    onOpenChange(o);
  }

  async function submit() {
    await takedown.mutateAsync({ site, id: mediaId.trim() || undefined });
    close(false);
  }

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{t("platform.takedownTitle")}</DialogTitle>
          <DialogDescription>{t("platform.takedownIntro")}</DialogDescription>
        </DialogHeader>
        <div className="grid gap-3">
          <Field label={t("platform.takedownSite")} htmlFor="td-site">
            <select id="td-site" value={site} onChange={(e) => setSite(e.target.value)} className="h-9 rounded-md border bg-background px-2 text-sm">
              <option value="" />
              {sites.map((x) => (
                <option key={x} value={x}>
                  {x}
                </option>
              ))}
            </select>
          </Field>
          <Field label={t("platform.takedownId")} htmlFor="td-id">
            <Input id="td-id" value={mediaId} onChange={(e) => setMediaId(e.target.value)} autoComplete="off" className="font-mono" />
          </Field>
          {site && (
            <Field label={t("platform.takedownType", { site })} htmlFor="td-type">
              <Input id="td-type" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" className="font-mono" />
            </Field>
          )}
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={() => close(false)}>
            {t("platform.cancel")}
          </Button>
          <Button variant="destructive" disabled={!ok || takedown.isPending} onClick={() => void submit()}>
            {takedown.isPending && <Loader2 className="animate-spin" />}
            {t("platform.takedownConfirm")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

const MIB = 1024 * 1024;

/** Per-project limits of /v1/transforms results, plus a purge of finished ones. */
export function TransformsCard({ project }: { project: Project }) {
  const t = useT();
  const { canManage } = useRole();
  const { data } = useQuery(transformLimitsQuery(project.id));
  const save = useSetTransformLimits(project.id);
  const purge = usePurgeTransforms(project.id);
  const [active, setActive] = useState<string | null>(null);
  const [mib, setMib] = useState<string | null>(null);
  const [minutes, setMinutes] = useState<string | null>(null);

  if (!data) return null;
  const vActive = active ?? String(data.max_active);
  const vMib = mib ?? String(Math.round(data.max_bytes / MIB));
  const vMin = minutes ?? String(Math.round(data.max_ttl_sec / 60));
  const d = data.defaults;
  const h = data.hard;
  const dirty = active !== null || mib !== null || minutes !== null;

  function submit() {
    save.mutate(
      { max_active: Number(vActive), max_bytes: Math.round(Number(vMib) * MIB), max_ttl_sec: Math.round(Number(vMin) * 60) },
      {
        onSuccess: () => {
          setActive(null);
          setMib(null);
          setMinutes(null);
        },
      },
    );
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">{t("platform.transformsTitle")}</CardTitle>
        <CardDescription>{t("platform.transformsDesc")}</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-4">
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label={t("platform.limitActive")} htmlFor="tl-active">
            <Input id="tl-active" type="number" min={1} max={h.max_active} value={vActive} onChange={(e) => setActive(e.target.value)} disabled={!canManage} />
          </Field>
          <Field label={t("platform.limitBytes")} htmlFor="tl-mib">
            <Input id="tl-mib" type="number" min={1} max={Math.round(h.max_bytes / MIB)} value={vMib} onChange={(e) => setMib(e.target.value)} disabled={!canManage} />
          </Field>
          <Field label={t("platform.limitTtl")} htmlFor="tl-min">
            <Input id="tl-min" type="number" min={1} max={Math.round(h.max_ttl_sec / 60)} value={vMin} onChange={(e) => setMinutes(e.target.value)} disabled={!canManage} />
          </Field>
        </div>
        <p className="text-xs text-muted-foreground">
          {t("platform.limitsHint", {
            active: String(d.max_active),
            mib: String(Math.round(d.max_bytes / MIB)),
            min: String(Math.round(d.max_ttl_sec / 60)),
            hactive: String(h.max_active),
            hmib: String(Math.round(h.max_bytes / MIB)),
            hmin: String(Math.round(h.max_ttl_sec / 60)),
          })}
        </p>
        <p className="text-xs text-muted-foreground">
          {t("platform.limitsLoad", {
            active: String(data.active),
            mib: String(Math.round(data.bytes / MIB)),
            ready: String(data.counts.ready ?? 0),
            failed: String(data.counts.failed ?? 0),
          })}
        </p>
        <div className="flex flex-wrap items-center justify-end gap-2">
          <Button variant="ghost" disabled={!canManage || purge.isPending || !(data.counts.failed ?? 0)} onClick={() => purge.mutate({ scope: "failed" })}>
            {t("platform.purgeFailedBtn")}
          </Button>
          <Button
            variant="outline"
            disabled={!canManage || purge.isPending || !((data.counts.ready ?? 0) + (data.counts.failed ?? 0))}
            onClick={() => {
              if (window.confirm(t("platform.purgeConfirm"))) purge.mutate({ scope: "all" });
            }}
          >
            {t("platform.purgeAllBtn")}
          </Button>
          <Button disabled={!canManage || !dirty || save.isPending} onClick={submit}>
            {save.isPending && <Loader2 className="animate-spin" />}
            {t("platform.limitsSave")}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}
