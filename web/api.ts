type Folder = { id: string; name: string; parent: string; emoji?: string };
type Bookmark = { id: string; title: string; url: string; folder: string; note?: string; icon?: string; iconVersion?: string };
type LibraryData = { folders: Folder[]; bookmarks: Bookmark[]; pins: string[] };
type BookmarkView = LibraryData & { revision: number; route: string; counts: Record<string, number>; total: number; inbox: number; matchedFolders: string[]; bookmarkCount: number; resultCount: number; offset: number };
type ExtensionKey = { id: string; name: string; created: number };
type IconJobPreview = { candidates: number; existing: number; cleared: number; digest: string };
type IconJobStatus = "idle" | "running" | "completed" | "interrupted";
type IconJob = { id?: string; status: IconJobStatus; total?: number; succeeded?: number; skipped?: number; failed?: number; reasons?: Record<string, number> };

class RequestError extends Error {
  constructor(public readonly status: number, message: string) {
    super(message);
  }
}

const navAPI = (() => {
  let csrf = "";
  let extensionOrigin = "";

  async function request<T>(path: string, method = "GET", values?: unknown): Promise<T> {
    const headers = new Headers({ Accept: "application/json" });
    if (method !== "GET") headers.set("X-CSRF-Token", csrf);
    if (values !== undefined) headers.set("Content-Type", "application/json");
    let response: Response;
    try {
      response = await fetch(path, { method, headers, body: JSON.stringify(values) });
    } catch {
      throw new RequestError(0, "无法连接到收藏服务，请重试");
    }
    if (!response.ok) {
      if (response.status === 401) location.replace("/login");
      const error: { message?: string } | null = await response.json().catch(() => null);
      throw new RequestError(response.status, error?.message || "请求失败，请重试");
    }
    return response.status === 204 ? undefined as T : await response.json() as T;
  }

  return {
    async session() {
      ({ csrf, extensionOrigin } = await request<{ csrf: string; extensionOrigin: string }>("/api/session"));
    },
    extensionOrigin: () => extensionOrigin,
    view: (params: URLSearchParams) => request<BookmarkView>("/api/view?" + params),
    selection: (params: URLSearchParams) => request<string[]>("/api/view?" + params),
    urls: (revision: number, ids: string[]) => request<string[]>("/api/selection/urls", "POST", {revision, ids}),
    command: (values: unknown) => request<{revision:number}>("/api/command", "POST", values),
    importItems: (values: unknown) => request<{revision:number; folders:number; bookmarks:number; skipped:number}>("/api/import", "POST", values),
    deleteItems: (revision: number, bookmarkIds: string[], folderId: string) =>
      request<{ revision: number }>("/api/library/delete", "POST", { revision, bookmarkIds, folderId }),
    logout: () => request<void>("/api/logout", "POST"),
    keys: () => request<ExtensionKey[]>("/api/extension-keys"),
    issueKey: (name: string) => request<ExtensionKey & { token: string }>("/api/extension-keys", "POST", { name }),
    revokeKey: (id: string) => request<void>("/api/extension-keys/" + encodeURIComponent(id), "DELETE"),
    iconJobPreview: () => request<IconJobPreview>("/api/icon-jobs/preview"),
    startIconJob: (digest: string) => request<IconJob>("/api/icon-jobs", "POST", { digest }),
    iconJobCurrent: () => request<IconJob>("/api/icon-jobs/current"),
    refreshIcon: (id: string, revision: number) =>
      request<{ iconVersion: string }>("/api/icons/" + encodeURIComponent(id) + "/refresh", "POST", { revision }),
  };
})();
