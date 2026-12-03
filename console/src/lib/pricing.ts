/** An aggregate can carry a currency only when every contributing model supplies the same one. */
export function commonCurrency(currencies: (string | undefined)[]): string | undefined {
  const first = currencies[0];
  return first && currencies.every(currency => currency === first) ? first : undefined;
}
