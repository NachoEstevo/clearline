import type { Config } from "tailwindcss";

const config: Config = {
  content: [
    "./src/pages/**/*.{js,ts,jsx,tsx,mdx}",
    "./src/components/**/*.{js,ts,jsx,tsx,mdx}",
    "./src/app/**/*.{js,ts,jsx,tsx,mdx}",
  ],
  theme: {
    extend: {
      colors: {
        wise: {
          canvas: "#F2F5F7",
          surface: "#FFFFFF",
          subtle: "#E8ECEA",
          border: "#D8E0DC",
          forest: "#163300",
          "forest-soft": "#244708",
          bright: "#9FE870",
          "bright-hover": "#8FD95F",
          ink: "#0E0F0C",
          muted: "#454745",
          danger: "#D03238",
          "danger-bg": "#FDF2F2",
          amber: "#945700",
          "amber-bg": "#FEF7E6",
        },
      },
      fontFamily: {
        sans: ["var(--font-sans)", "system-ui", "sans-serif"],
        display: ["var(--font-display)", "system-ui", "sans-serif"],
        mono: ["var(--font-mono)", "ui-monospace", "SFMono-Regular", "monospace"],
      },
    },
  },
  plugins: [],
};

export default config;
