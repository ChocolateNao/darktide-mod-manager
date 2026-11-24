import { useEffect, useState } from "react";

import * as api from "@/bridge/client";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { useUninstallMod } from "@/hooks/mutations";
import { t } from "@/lib/i18n";
import type { Mod } from "@/types/domain";

interface UninstallConfirmDialogProps {
  mod: Mod;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}

/** The one confirmation for removing a mod, shared by the table and the conflict panel. */
export function UninstallConfirmDialog({
  mod,
  open,
  onOpenChange,
}: UninstallConfirmDialogProps) {
  const uninstall = useUninstallMod();
  const [trashAvailable, setTrashAvailable] = useState(false);

  useEffect(() => {
    if (!open || !mod.external) return;

    api
      .trashAvailable()
      .then(setTrashAvailable)
      .catch(() => setTrashAvailable(false));
  }, [open, mod.external]);

  const remove = (trash: boolean) =>
    uninstall.mutate({ id: mod.id, purgeCache: false, trash });

  return (
    <AlertDialog open={open} onOpenChange={onOpenChange}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>
            {mod.external
              ? t("mods.deleteExternalTitle", { name: mod.name })
              : t("mods.uninstallConfirm", { name: mod.name })}
          </AlertDialogTitle>
          <AlertDialogDescription>
            {mod.external
              ? t("mods.deleteExternalHint")
              : t("mods.deleteKnownHint")}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{t("common.cancel")}</AlertDialogCancel>
          {mod.external ? (
            <>
              {trashAvailable ? (
                <AlertDialogAction
                  variant="outline"
                  onClick={() => remove(true)}
                >
                  {t("mods.moveToTrash")}
                </AlertDialogAction>
              ) : null}
              <AlertDialogAction
                variant="destructive"
                onClick={() => remove(false)}
              >
                {t("mods.deletePermanently")}
              </AlertDialogAction>
            </>
          ) : (
            <AlertDialogAction
              variant="destructive"
              onClick={() => remove(false)}
            >
              {t("mods.uninstall")}
            </AlertDialogAction>
          )}
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
