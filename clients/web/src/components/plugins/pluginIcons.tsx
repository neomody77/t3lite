import {
  ActivityIcon,
  BookOpenIcon,
  ChartNoAxesColumnIcon,
  ClockIcon,
  DatabaseIcon,
  FileTextIcon,
  FolderIcon,
  PuzzleIcon,
  SparklesIcon,
  TerminalIcon,
  TimerIcon,
  WrenchIcon,
} from "lucide-react";
import type { ComponentType } from "react";

const PLUGIN_ICON_MAP: Readonly<Record<string, ComponentType<{ className?: string }>>> = {
  "book-open": BookOpenIcon,
  book: BookOpenIcon,
  "chart-bar": ChartNoAxesColumnIcon,
  "bar-chart": ChartNoAxesColumnIcon,
  usage: ChartNoAxesColumnIcon,
  clock: ClockIcon,
  timer: TimerIcon,
  puzzle: PuzzleIcon,
  "file-text": FileTextIcon,
  database: DatabaseIcon,
  folder: FolderIcon,
  terminal: TerminalIcon,
  activity: ActivityIcon,
  sparkles: SparklesIcon,
  wrench: WrenchIcon,
};

export function resolvePluginIcon(icon?: string): ComponentType<{ className?: string }> {
  if (!icon) return PuzzleIcon;
  return PLUGIN_ICON_MAP[icon.trim().toLowerCase()] ?? PuzzleIcon;
}
