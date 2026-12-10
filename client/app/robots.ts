import type { MetadataRoute } from "next";

export default function robots(): MetadataRoute.Robots {
  const base =
    process.env.NEXT_PUBLIC_SITE_URL || "https://virtual.ykaycollege.com";
  return {
    rules: [
      {
        userAgent: "*",
        allow: [
          "/",
          "/subjects/",
          "/programmes/",
          "/tutors/",
          "/blog/",
          "/online-classes",
          "/cbt",
          "/exam-prep",
          "/cohorts",
          "/about",
          "/private-tuition",
          "/for-schools",
          "/corporate-training",
          "/careers",
          "/become-tutor",
          "/help/",
        ],
        disallow: [
          "/admin",
          "/api",
          "/dashboard",
          "/student-dashboard",
          "/tutor-dashboard",
          "/lms",
          "/messages",
          "/notifications",
          "/chat",
          "/saved",
          "/checkout",
          "/receipts",
          "/onboarding",
          "/auth",
          "/logout",
          "/search",
          "/offline",
          "/account",
        ],
      },
    ],
    sitemap: `${base}/sitemap.xml`,
  };
}
