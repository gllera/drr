// design-boot.ts — the single module entry for design.html. Importing app boots
// the REAL app (app.ts self-runs on import); importing design mounts the harness
// control panel on srr:ready. One entry script keeps the page to a single
// bundle: two module scripts once made Parcel hoist a shared bundle whose
// evaluation order the page could not control.
// design.ts itself stays app-free so the unit tests can import it in isolation.
import "./app"
import "./design"
