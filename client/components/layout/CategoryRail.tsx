"use client";

import Link from "next/link";
import { utmeLabel } from "@/lib/exam-year";
import { usePathname } from "next/navigation";
import {
  Home,
  BookOpenCheck,
  MonitorPlay,
  GraduationCap,
  Globe2,
  Star,
  FileCheck,
} from "lucide-react";
import { cn } from "@/lib/utils";

// Category rail - reference-grade left navigation used on product pages
// (Home Tutoring · UTME · GMAT Prep · Entrance Exam ·
// Online Classes · Digital Skills · YK-Virtual Plus, mapped to YK-Virtual pages).

const CATEGORIES = [
  { label: "Home Tutoring", href: "/hometutors", icon: <Home size={16} /> },
  {
    // Getter: read at render so the cycle year follows the calendar.
    get label() {
      return `${utmeLabel()} Prep`;
    },
    href: "/utme",
    icon: <FileCheck size={16} />,
  },
  { label: "GMAT Prep", href: "/gmat", icon: <GraduationCap size={16} /> },
  {
    label: "Entrance Exams",
    href: "/entrance-exam",
    icon: <BookOpenCheck size={16} />,
  },
  { label: "Test Prep", href: "/test-prep", icon: <FileCheck size={16} /> },
  {
    label: "Online Classes",
    href: "/online-classes",
    icon: <MonitorPlay size={16} />,
  },
  {
    label: "Digital Skills",
    href: "/digital-skills",
    icon: <Globe2 size={16} />,
  },
  { label: "YK-Virtual Plus", href: "/plus", icon: <Star size={16} /> },
];

export function CategoryRail() {
  const pathname = usePathname();
  return (
    <nav
      aria-label="Categories"
      className="rounded-2xl border border-black/10 bg-white p-2 shadow-soft"
    >
      <p className="px-3 pb-2 pt-2 text-[10px] font-bold uppercase tracking-wider text-[#0F2A1A]/65">
        Categories
      </p>
      <ul className="space-y-0.5">
        {CATEGORIES.map((c) => {
          const active = pathname === c.href;
          return (
            <li key={`${c.label}-${c.href}`}>
              <Link
                href={c.href}
                className={cn(
                  "flex items-center gap-3 rounded-xl px-3 py-2.5 text-sm font-semibold transition-colors",
                  active
                    ? "bg-[#D6FF57] text-[#0F2A1A]"
                    : "text-[#0F2A1A]/75 hover:bg-[#F9F6ED]",
                )}
              >
                <span className={cn(active ? "text-[#0F2A1A]" : "text-[#0F2A1A]")}>
                  {c.icon}
                </span>
                {c.label}
              </Link>
            </li>
          );
        })}
      </ul>
    </nav>
  );
}
