// Run from apps/server; reads only the checked-in shared keybinding definitions.
import { writeFileSync } from 'node:fs';
import { DEFAULT_KEYBINDINGS } from '../../../../packages/shared/src/keybindings.ts';
import { STATIC_KEYBINDING_COMMANDS } from '../../../../packages/contracts/src/keybindings.ts';
writeFileSync(process.argv[2], JSON.stringify({ rules: DEFAULT_KEYBINDINGS, commands: STATIC_KEYBINDING_COMMANDS }, null, 2) + '\n');
