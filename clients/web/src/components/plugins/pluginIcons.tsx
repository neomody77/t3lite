import {
  ActivityIcon,
  BookOpenIcon,
  ChartNoAxesColumnIcon,
  ClockIcon,
  Columns3Icon,
  DatabaseIcon,
  FileTextIcon,
  FolderIcon,
  LayoutDashboardIcon,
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
  "layout-dashboard": LayoutDashboardIcon,
  dashboard: LayoutDashboardIcon,
  board: LayoutDashboardIcon,
  kanban: Columns3Icon,
  columns: Columns3Icon,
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
