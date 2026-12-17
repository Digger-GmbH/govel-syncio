import { mount } from "./connections.js?v=0.3.11";

export function mountSyncioAdmin(root, opts) {
  return mount(root, opts);
}

if (typeof window !== "undefined") {
  window.GovelSyncioAdmin = { mount: mountSyncioAdmin };
}
