// The demo's MongoDB (docs/DEMO.md): the shop's catalogue, which the
// mongodb collector reads the statistics of. Its products, regions and
// warehouses are the fake shop's (demo/feed/world.go): three products with
// their SKUs and prices, three regions with their currencies, four
// warehouses in their regions. Each product has 40 reviews. Run with
// mongosh, on the database catalog.
db = db.getSiblingDB("catalog");
db.products.insertMany([
  { sku: "LMP-01", name: "lamp", price: 49 },
  { sku: "CHR-02", name: "chair", price: 129 },
  { sku: "DSK-03", name: "desk", price: 349 },
]);
db.products.createIndex({ sku: 1 }, { unique: true, name: "sku" });
db.regions.insertMany([
  { _id: "eu", currency: "EUR", countries: ["BG", "DE", "FR"] },
  { _id: "us", currency: "USD", countries: ["US"] },
  { _id: "apac", currency: "SGD", countries: ["JP", "SG"] },
]);
db.warehouses.insertMany([
  { _id: "sofia", region: "eu" },
  { _id: "berlin", region: "eu" },
  { _id: "newark", region: "us" },
  { _id: "singapore", region: "apac" },
]);
db.warehouses.createIndex({ region: 1 }, { name: "region" });
const reviews = [];
for (const sku of ["LMP-01", "CHR-02", "DSK-03"]) {
  for (let i = 0; i < 40; i++) {
    reviews.push({ sku, stars: 1 + ((i * 7) % 5), text: "Review " + (i + 1) + " of " + sku });
  }
}
db.reviews.insertMany(reviews);
db.reviews.createIndex({ sku: 1, stars: -1 }, { name: "sku_stars" });
// Reads, so the indexes have been used when the demo is recorded.
for (const sku of ["LMP-01", "CHR-02", "DSK-03"]) {
  db.products.findOne({ sku });
  db.reviews.find({ sku }).sort({ stars: -1 }).limit(5).toArray();
}
db.warehouses.find({ region: "eu" }).toArray();
