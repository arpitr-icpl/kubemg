/**
 * Copy allowed past the budget in `copyBudget.test.ts`, and why. The list may
 * only shrink: shorten the sentence before adding a line here.
 */
export const ALLOWED: readonly { file: string; text: string; why: string }[] = [
  {
    file: 'MfaSteps.tsx',
    text: 'Your organisation requires a second factor.',
    why: 'the reason a sign-in stopped here, and nothing else on the screen gives it',
  },
  {
    file: 'VulnScanningPanel.tsx',
    text: 'Open source ({recommendation.license}), by Aqua Security.',
    why: 'whose software is about to be installed, under which licence and where',
  },
]
