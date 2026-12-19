// The values left to fill: the engine's warnings of reason placeholder, each a string of the person's own that still holds REPLACE.
// The page lists them apart from the other warnings, under "To fill before you deploy", and says what each value is in plain words,
// by the shape of its path; a path of no shape here is said as it is.

// placeholder is the engine's reason of a warning about a value left to fill.
export const placeholder = 'placeholder';

// isPlaceholder says whether the warning w is about a value left to fill.
export function isPlaceholder(w) {
  return w.reason === placeholder;
}

// The words of each path that the starters, the add form and the recipes write a placeholder at: a Binding's channel (on a webhook
// connection, the channel as the connection reads it from an event, not an ID), the bot of a botMessage trigger, a trigger's prompt,
// an AgentBackend's URL and the account a webhook connection's agent works as.
const words = [
  [/^spec\.chat\.channel$/, (platform) => (platform === 'webhook' ? 'the channel, as its connection reads it from an event' : 'the channel\'s ID')],
  [/^spec\.chat\.triggers\[\d+\]\.from\.id$/, () => 'the ID of the bot whose posts start a run'],
  [/^spec\.chat\.triggers\[\d+\]\.promptTemplate$/, () => 'the prompt the agent gets'],
  [/^spec\.url$/, () => 'the agent\'s URL'],
  [/^spec\.webhook\.identity$/, () => 'the account the agent works as on the source'],
];

// whatItIs says what the value at path is, in plain words: platform is the platform of its object (a Binding's connection's, or a
// ChatConnection's), '' when it is not known. A path of no known shape is said as it is.
export function whatItIs(path, platform) {
  for (const [shape, says] of words) {
    if (shape.test(path)) {
      return says(platform);
    }
  }
  return path;
}
