/* A field that names something the machine has must offer what the machine has.
 *
 * The firewall took the interface as free text, with a placeholder reading
 * "any interface". That is not merely inconvenient. pf will generally accept a
 * name that is not on this machine -- interfaces come and go, so it has to --
 * so a typo produces a rule that matches nothing, in a ruleset that loaded
 * cleanly and reported no error. For a block rule that is a hole somebody
 * believes is closed, and nothing anywhere says otherwise.
 *
 * The panel already knew the answer. netinfo enumerates every interface with
 * its role and network, and the net module publishes them as Facts precisely
 * so other modules can read them; the firewall was simply never asked.
 *
 * So the rule is general rather than about the two fields that prompted it:
 * where a form asks for an interface, it offers the ones that are there. Free
 * text stays reachable -- an interface that is down, a pf group, a macro --
 * but as an explicit choice rather than the default, so the wrong thing stops
 * being the easy thing.
 */
import { existsSync, readFileSync, readdirSync } from 'node:fs';

let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

/* Every module that ships a page, read from the tree.
 *
 * At 0.98.0 the OpenBSD modules went, and with them the firewall page this
 * rule was written against and the picker it checked for by name. The rule
 * itself is not about pf and stays: the nftables firewall will ask for an
 * interface too, and this is what stops it asking with a bare text box. */
const modules = readdirSync(new URL('../modules/', import.meta.url), { withFileTypes: true })
  .filter((d) => d.isDirectory() && existsSync(new URL(`../modules/${d.name}/ui/index.js`, import.meta.url)))
  .map((d) => d.name);

/* Every text input whose placeholder or label says it wants an interface.
 *
 * Matching on what the field tells the person, not on the variable's name: the
 * two that had this bug were both called `on`, and anchoring on that would
 * pass the moment somebody called the next one `iface`. This is the same
 * mistake as guarding editBox by name, which cost a round.
 */
const WANTS_INTERFACE = /interface|em0|egress|which way out/i;

for (const id of modules) {
  const src = readFileSync(new URL(`../modules/${id}/ui/index.js`, import.meta.url), 'utf8');

  for (const m of src.matchAll(/el\('input',\s*\{([^}]*)\}/g)) {
    const attrs = m[1];
    if (!/type:\s*'text'/.test(attrs)) continue;
    const placeholder = (attrs.match(/placeholder:\s*'([^']*)'/) || [])[1] || '';
    if (!WANTS_INTERFACE.test(placeholder)) continue;

    // The escape hatch inside interfaceField is a text input by design, and it
    // is reached only after choosing "something else".
    if (/em0, egress/.test(placeholder)) continue;

    check(`${id}: no bare text box asks for an interface (${placeholder})`,
      false,
      'offer the interfaces the machine has; free text is the explicit fallback');
  }
}

console.log(failed
  ? `\nfield choices: ${failed} wrong`
  : '\nfield choices: a field naming a machine fact offers what the machine has');
process.exit(failed ? 1 : 0);
