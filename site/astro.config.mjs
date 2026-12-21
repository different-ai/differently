// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLinksValidator from 'starlight-links-validator';

const repo = 'https://github.com/different-ai/differently';

export default defineConfig({
  site: 'https://different-ai.github.io',
  base: '/differently',
  trailingSlash: 'always',
  integrations: [
    starlight({
      title: 'Differently',
      description: 'Open-source infrastructure you control: place sandboxes across your execution pools by policy, and deploy applications from their Helm chart into your own cloud account.',
      logo: { light: './src/assets/mark-light.svg', dark: './src/assets/mark-dark.svg', alt: 'Differently' },
      favicon: '/favicon.svg',
      social: [{ icon: 'github', label: 'GitHub', href: repo }],
      editLink: { baseUrl: `${repo}/edit/pre-release/` },
      customCss: ['./src/styles/docs.css'],
      head: [
        { tag: 'link', attrs: { rel: 'preconnect', href: 'https://fonts.googleapis.com' } },
        { tag: 'link', attrs: { rel: 'preconnect', href: 'https://fonts.gstatic.com', crossorigin: true } },
        {
          tag: 'link',
          attrs: {
            rel: 'stylesheet',
            href: 'https://fonts.googleapis.com/css2?family=Inter:wght@400;500;600&family=JetBrains+Mono:wght@400;500&display=swap',
          },
        },
        { tag: 'script', attrs: { type: 'module', src: '/differently/mermaid-init.js' } },
        // Where a program finds the docs as Markdown (scripts/sync-docs.mjs writes it).
        { tag: 'link', attrs: { rel: 'alternate', type: 'text/plain', title: 'llms.txt', href: '/differently/llms.txt' } },
      ],
      plugins: [starlightLinksValidator({ errorOnLocalLinks: false })],
      sidebar: [
        { label: 'Start here', items: [
          { label: 'Overview', link: '/docs/' },
          { label: 'Differently explained', link: '/docs/explainer/' },
          { label: 'Vocabulary', link: '/docs/vocabulary/' },
          { label: 'Quickstart', link: '/docs/guides/quickstart/' },
          { label: 'With a coding agent', link: '/docs/guides/agents/' },
          { label: 'Questions people ask', link: '/docs/faq/' },
          { label: 'Features', link: '/docs/features/' },
          { label: 'One baseline on every provider', link: '/docs/guides/baselines/' },
          { label: 'Deploy anywhere', link: '/docs/deploy/' },
          { label: 'The local console', link: '/docs/guides/local-console/' },
          { label: 'Admin console', link: '/docs/guides/console/' },
          { label: 'Choose where sandboxes run', link: '/docs/guides/sandbox-choices/' },
          { label: 'OpenSandbox pools', link: '/docs/guides/opensandbox-pools/' },
          { label: 'Organization onboarding', link: '/docs/guides/organization-onboarding/' },
          { label: 'Hybrid overflow', link: '/docs/guides/hybrid-overflow/' },
          { label: 'Keys and providers', link: '/docs/guides/keys-and-providers/' },
          { label: 'Keep it in version control', link: '/docs/guides/installation/' },
          { label: 'Keep the setup in a file', link: '/docs/guides/setup-file/' },
          { label: 'Keep the clusters in a file', link: '/docs/guides/infrastructure-file/' },
          { label: 'Portable workspace storage', link: '/docs/guides/workspace-storage/' },
          { label: 'Storage allocations', link: '/docs/guides/storage-allocations/' },
          { label: 'OpenWork on Differently', link: '/docs/guides/openwork/' },
        ] },
        { label: 'Applications', items: [
          { label: 'The end state and the case for it', link: '/docs/stacks/overview/' },
          { label: 'Deploy an application', link: '/docs/stacks/deploy/' },
          { label: 'Deploy with no cluster', link: '/docs/stacks/without-a-cluster/' },
          { label: 'Where a stack runs', link: '/docs/stacks/platforms/' },
          { label: 'Render and apply a folder', link: '/docs/stacks/render/' },
          { label: 'Automatic updates', link: '/docs/stacks/updates/' },
          { label: 'Deploy from GitHub Actions', link: '/docs/stacks/ci/' },
          { label: 'Verify on real accounts', link: '/docs/stacks/verification/' },
          { label: 'Chart contract', link: '/docs/stacks/chart-contract/' },
        ] },
        { label: 'Reference', items: [
          { label: 'HTTP API', link: '/docs/reference/api/' },
          { label: 'CLI', link: '/docs/reference/cli/' },
          { label: 'TypeScript SDK', link: '/docs/sdks/typescript/' },
          { label: 'Python SDK', link: '/docs/sdks/python/' },
          { label: 'Go SDK', link: '/docs/sdks/go/' },
          { label: 'Adapter specification', link: '/docs/adapters/specification/' },
          { label: 'Store drivers', link: '/docs/adapters/stores/' },
        ] },
        { label: 'Providers', items: [{ autogenerate: { directory: 'docs/providers' } }] },
        { label: 'Deploy and operate', items: [{ autogenerate: { directory: 'docs/deploy' } }] },
        { label: 'Concepts', items: [
          { label: 'Architecture', link: '/docs/architecture/' },
          { label: 'Placement policy', link: '/docs/scheduling/placement-policy/' },
          { label: 'Capacity', link: '/docs/scheduling/capacity/' },
          { label: 'Load simulator', link: '/simulator/' },
          { label: 'Storage and lifecycle', link: '/docs/storage-and-lifecycle/' },
          { label: 'Reliability and performance', link: '/docs/reliability-and-performance/' },
        ] },
        { label: 'Security', items: [{ autogenerate: { directory: 'docs/security' } }] },
        { label: 'Compare', items: [
          { label: 'Sandbox providers compared', link: '/compare/' },
          { label: 'Feature parity', link: '/docs/feature-parity/' },
          { label: 'Competitive landscape', link: '/docs/competitive-landscape/' },
        ] },
        { label: 'Project', items: [
          { label: 'Roadmap', link: '/docs/roadmap/' },
          { label: 'Backlog', link: '/docs/backlog/' },
          { label: 'Proofs of concept', link: '/docs/proof-of-concepts/' },
          { label: 'OpenSandbox spike', link: '/docs/research/opensandbox-spike/' },
          { label: 'Cloud integration standards', link: '/docs/research/cloud-integration-standards/' },
          { label: 'Need recipes', link: '/docs/research/need-recipes/' },
          { label: 'Needs an organization runs', link: '/docs/research/integration-needs/' },
          { label: 'AWS readiness', link: '/docs/research/cloud-readiness-aws/' },
          { label: 'Azure readiness', link: '/docs/research/cloud-readiness-azure/' },
          { label: 'Google Cloud readiness', link: '/docs/research/cloud-readiness-gcp/' },
          { label: 'Acceptance scenarios', link: '/docs/acceptance-scenarios/' },
          { label: 'Maintaining', link: '/docs/maintaining/' },
        ] },
      ],
    }),
  ],
});
