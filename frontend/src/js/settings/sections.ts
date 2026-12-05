// settings/sections.ts — the Settings page's sections, in the order the
// section list shows them (D206): this device's first (Reading,
// Shortcuts), then the server's, shared by every device (Feeds, Categories,
// Recipes, Store & data, Configuration). Each is its own module; types.ts is
// the contract the page holds them to.

import { mount as mountCategories } from "./categories"
import { mount as mountConfig } from "./config"
import { mount as mountFeeds } from "./feeds"
import { mount as mountReading } from "./reading"
import { mount as mountRecipes } from "./recipes"
import { mount as mountShortcuts } from "./shortcuts"
import { mount as mountStore } from "./store"
import type { SectionDef } from "./types"

export const SECTIONS: readonly SectionDef[] = [
   {
      id: "reading",
      label: "Reading",
      group: "device",
      subtitle: "Show read, relevance, text, image proxy, player speed",
      mount: mountReading,
   },
   { id: "shortcuts", label: "Shortcuts", group: "device", subtitle: "Keys and touch gestures", mount: mountShortcuts },
   { id: "feeds", label: "Feeds", group: "server", subtitle: "Add, edit and check feeds", mount: mountFeeds },
   {
      id: "categories",
      label: "Categories",
      group: "server",
      subtitle: "Topic tree and relevance profile",
      mount: mountCategories,
   },
   { id: "recipes", label: "Recipes", group: "server", subtitle: "Shared feed pipelines", mount: mountRecipes },
   {
      id: "store",
      label: "Store & data",
      group: "server",
      subtitle: "Fetching, duplicates, OPML, store check",
      mount: mountStore,
   },
   { id: "config", label: "Configuration", group: "server", subtitle: "The whole store as YAML", mount: mountConfig },
]
