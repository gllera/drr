// testkit/config-schema.ts — test support for the configuration editor's assists (D214): a
// hand-written schema shaped like the document drr writes (backend/cmd_config_export.go's configDoc, docFeed
// over engine.FeedConfig, categoryConfig, treeSourcesConfig, engine.Recipe; a transform's spec as aitx.Parse
// reads it), with the hints the generated schema carries (the `source` of each ref kind: the recipes' and the
// transforms' names, the feeds' URLs, the feeds' tags). The member names and their nesting are the real
// ones, so the readers' tests run over the real document's shape. The docs are short stand-ins.

import type { SchemaNode, StepDoc } from "../manage/config-schema"

const steps: SchemaNode = {
   kind: "list",
   doc: "The steps each new article goes through, in order.",
   item: { kind: "text", step: true },
}
const ingest: SchemaNode = {
   kind: "text",
   doc: "Where the articles come from: a built-in step or a command.",
   step: true,
}
const secrets: SchemaNode = { kind: "list", doc: "The secret scopes the commands may read.", item: { kind: "text" } }
const tagRefs = (doc: string): SchemaNode => ({ kind: "list", doc, item: { kind: "text", ref: "tag" } })
const feedRefs = (doc: string): SchemaNode => ({ kind: "list", doc, item: { kind: "text", ref: "feed" } })

const spec: SchemaNode = {
   kind: "record",
   fields: {
      use: { kind: "text", doc: "What the transform writes.", values: ["rewrite", "summary", "digest"] },
      prompt: { kind: "text", doc: "What the model is asked to do.", prose: true, required: true },
      fields: {
         kind: "map",
         doc: "The answer's fields: a name, then its type.",
         default: "none",
         limits: "1–20 fields",
         example: "title: text",
         required: true,
         item: { kind: "text" },
      },
      template: { kind: "text", doc: "The card's HTML, with the fields in {{…}}.", required: true },
      title: { kind: "text", doc: "The article's new title, with the fields in {{…}}." },
      dedup: { kind: "list", doc: "The fields that key a card for dedup.", item: { kind: "text" } },
   },
}

const recipe: SchemaNode = { kind: "record", fields: { ingest, pipe: steps, secrets } }

const branch: SchemaNode = {
   kind: "record",
   label: ["id", "path"],
   fields: {
      id: { kind: "int", doc: "The branch's id; none for a new branch." },
      path: { kind: "text", doc: "The branch's place in the tree, a/b/c.", required: true },
      description: { kind: "text", doc: "What belongs in the branch, for the sorter.", prose: true },
      tags: tagRefs("The tags whose articles the branch claims."),
      feeds: feedRefs("The feeds, by URL, whose articles the branch claims."),
      closed: { kind: "bool", doc: "A closed branch takes only its own sources' articles." },
      tier: {
         kind: "text",
         doc: "A fixed relevance tier for the branch.",
         values: ["skip", "maybe", "read", "must", "none"],
      },
   },
}

const feed: SchemaNode = {
   kind: "record",
   label: ["id", "title"],
   fields: {
      id: { kind: "int", doc: "The feed's id; none for a new feed." },
      title: { kind: "text", doc: "The feed's name.", required: true },
      url: { kind: "text", doc: "Where the feed is fetched from.", source: "feed", required: true },
      tag: { kind: "text", doc: "The feed's tag.", source: "tag", ref: "tag" },
      recipe: { kind: "text", doc: "The recipe the feed uses.", ref: "recipe" },
      ingest,
      pipe: steps,
      secrets,
      no_title: { kind: "bool", doc: "Articles show no title." },
      expire_days: {
         kind: "int",
         doc: "Days an article is kept. Lowering it deletes older ones.",
         default: "0, kept forever",
         limits: "0–36500 days",
      },
      dedup_days: { kind: "int", doc: "Days a seen article is remembered; 0 inherits, -1 never." },
      dedup_title: { kind: "bool", doc: "Dedup by title too." },
      check_minutes: { kind: "int", doc: "The least gap between two checks; 0 lets drr decide." },
      summarize: { kind: "bool", doc: "Write a summary of each new article." },
   },
}

export const SCHEMA: SchemaNode = {
   kind: "record",
   fields: {
      version: { kind: "int", doc: "The document's format version." },
      dedup_days: { kind: "int", doc: "Days a seen article is remembered, for every feed." },
      recipes: { kind: "map", doc: "Named ingest and pipe pairs a feed can use.", source: "recipe", item: recipe },
      watch: { kind: "map", doc: "Keyword watch rules: a name, then what it matches.", item: { kind: "text" } },
      transforms: {
         kind: "map",
         doc: "AI transforms: a name, then its spec.",
         source: "transform",
         item: { kind: "text", yaml: spec },
      },
      categories: { kind: "list", doc: "The category tree, depth first.", item: branch },
      relevance_profile: { kind: "text", doc: "What the reader wants to read, for the tiers.", prose: true },
      category_sources: {
         kind: "record",
         doc: "The tags and feeds the whole tree claims.",
         fields: { tags: tagRefs("The tags the tree claims."), feeds: feedRefs("The feeds, by URL, the tree claims.") },
      },
      feeds: { kind: "list", doc: "Every feed.", item: feed },
   },
}

export const STEPS: StepDoc[] = [
   {
      name: "#ai",
      doc: "Rewrites the article through a stored AI transform.",
      ingest: false,
      arg: { name: "name", ref: "transform" },
   },
   { name: "#digest", doc: "Writes one digest edition a day.", ingest: true },
   { name: "#embed", doc: "Embeds the media an article links to.", ingest: false },
   { name: "#feed", doc: "Reads an RSS or Atom feed.", ingest: true },
   { name: "#readability", doc: "Reads the article's web page.", ingest: false },
   {
      name: "#strip",
      doc: "Removes boilerplate from the content.",
      ingest: false,
      params: "select=<CSS selectors>, block=/regex/, max=25",
      example: "'#strip max=30'",
   },
]
