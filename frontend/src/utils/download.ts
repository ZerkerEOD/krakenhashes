/**
 * Direct same-origin download via a plain anchor click.
 *
 * largelist-optimization Phase 6: replaces the axios `responseType: 'blob'`
 * pattern for potentially HUGE files (potfile exports ~1.7 GB, uncracked
 * hashlists ~770 MB) — buffering those in the tab as a Blob doubled memory
 * and froze the UI. Auth rides along automatically: the session is an
 * httpOnly cookie (no Authorization header anywhere in the api service), and
 * SameSite=Lax permits same-origin top-level GET navigations.
 *
 * The empty `download` attribute forces download presentation while letting
 * the browser honor the server's Content-Disposition filename.
 */
export function triggerDirectDownload(relativeUrl: string): void {
  const link = document.createElement('a');
  link.href = relativeUrl;
  link.download = '';
  document.body.appendChild(link);
  link.click();
  link.parentNode?.removeChild(link);
}
