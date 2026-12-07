import { t } from "../i18n";

/** A staff role: a named set of console permissions. */
export interface StaffRole {
  id: number;
  name: string;
  color?: string;
  coOwner?: boolean;
  permissions: string[];
  members: number;
}

export interface StaffMember {
  userId: number;
  roleId: number;
  name: string;
  addedAt: string;
}

/** One block of the permission editor (from the server's catalogue). */
export interface StaffGroup {
  key: string;
  permissions: string[];
  routes: string[];
}

export interface StaffState {
  roles: StaffRole[];
  members: StaffMember[];
  catalog: StaffGroup[];
  self: { owner: boolean; userId?: number; role?: StaffRole };
}

/** The signed-in staff member, from bootstrap; absent for the owner. */
export interface StaffSession {
  id: number;
  name: string;
  role: StaffRole;
}

export function groupLabel(key: string): string {
  switch (key) {
    case "activity":
      return t("Activity");
    case "viewers":
      return t("Viewers");
    case "library":
      return t("Libraries");
    case "sources":
      return t("Sources");
    case "livetv":
      return t("Live TV");
    case "apps":
      return t("Apps");
    case "plugins":
      return t("Plugins");
    case "server":
      return t("Server");
    case "logs":
      return t("Logs");
    case "staff":
      return t("Administrators");
    default:
      return key;
  }
}

export function permissionLabel(id: string): string {
  if (id === "activity.control") return t("Stop and manage streams");
  if (id === "logs.view") return t("Read logs and the audit log");
  if (id === "staff.manage") return t("Manage administrators and roles");
  if (id.endsWith(".view")) return t("View");
  if (id.endsWith(".manage")) return t("Change");
  return id;
}

/**
 * Whether a staff role may open a console route. The owner (no staff
 * session) and co-owners see everything; others see Overview and the areas
 * their permissions name.
 */
export function staffCanOpen(
  staff: StaffSession | null | undefined,
  catalog: StaffGroup[],
  href: string,
): boolean {
  if (!staff || staff.role.coOwner) return true;
  if (href === "/") return true;
  const held = new Set(staff.role.permissions);
  return catalog.some(
    (g) =>
      g.permissions.some((p) => held.has(p)) &&
      // A parent page opens when any area under it does (Maintenance for
      // someone who may read the logs).
      g.routes.some((r) => href === r || href.startsWith(r + "/") || r.startsWith(href + "/")),
  );
}

/** Console routes per group, mirrored from internal/staff for the sidebar. */
export const STAFF_ROUTES: StaffGroup[] = [
  { key: "activity", permissions: ["activity.view", "activity.control"], routes: ["/activity"] },
  { key: "viewers", permissions: ["viewers.view", "viewers.manage"], routes: ["/viewers"] },
  {
    key: "library",
    permissions: ["library.view", "library.manage"],
    routes: ["/libraries", "/collections", "/metadata", "/recommendations", "/calendar"],
  },
  {
    key: "sources",
    permissions: ["sources.view", "sources.manage"],
    routes: ["/sources", "/releases", "/cache"],
  },
  { key: "livetv", permissions: ["livetv.view", "livetv.manage"], routes: ["/livetv"] },
  {
    key: "apps",
    permissions: ["apps.view", "apps.manage"],
    routes: ["/apps", "/services", "/playback"],
  },
  {
    key: "plugins",
    permissions: ["plugins.view", "plugins.manage"],
    routes: ["/plugins", "/flows"],
  },
  {
    key: "server",
    permissions: ["server.view", "server.manage"],
    routes: ["/server", "/notifications", "/maintenance", "/cluster"],
  },
  { key: "logs", permissions: ["logs.view"], routes: ["/maintenance/logs", "/maintenance/modlog"] },
  { key: "staff", permissions: ["staff.manage"], routes: ["/viewers/staff"] },
];
