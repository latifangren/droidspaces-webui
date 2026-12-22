// Single source for the version shown in the UI. Bump here (and in
// deploy/magisk/module.prop + update.json) on every release.
export const APP_VERSION = 'v7.6.0';
export const VERSION_CODE = 7600;
export const UPSTREAM_COMMIT = '863eed3';
export const UPSTREAM_COMMIT_FULL = '863eed3ccdefc265566d8d11c3dcd48bad86b9d0';

export const webuiVersion = APP_VERSION;
export const coreVersion = `${APP_VERSION} (Commit ${UPSTREAM_COMMIT})`;
export const moduleVersion = `${APP_VERSION} (${VERSION_CODE})`;
