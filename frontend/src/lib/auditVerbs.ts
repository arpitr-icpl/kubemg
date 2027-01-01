/** Plain names for the verbs that change an application. The keys are the
    server's (auditpolicy), and are what the filters and rules send. */
const APPLICATION_VERB_NAME: Readonly<Record<string, string>> = {
  'application-create': 'Create application',
  'application-update': 'Edit application',
  'application-delete': 'Delete application',
  'application-targets': 'Change what is included',
  'application-grant': 'Give access',
  'application-revoke': 'Remove access',
}

export const APPLICATION_VERBS: readonly string[] = Object.keys(APPLICATION_VERB_NAME)

/** A verb as it is drawn. One with no plain name is shown as written. */
export function verbName(verb: string): string {
  return APPLICATION_VERB_NAME[verb] ?? verb
}
